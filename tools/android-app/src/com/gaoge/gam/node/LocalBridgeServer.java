/*
 * Copyright 2026 Gaoge Agent Machine contributors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package com.gaoge.gam.node;

import android.net.Credentials;
import android.net.LocalServerSocket;
import android.net.LocalSocket;
import android.net.LocalSocketAddress;
import android.os.Build;
import android.os.Process;
import android.system.ErrnoException;
import android.system.Os;

import com.gaoge.gam.agent.Framing;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.concurrent.atomic.AtomicBoolean;

/** Authenticated same-UID local protocol server. */
public final class LocalBridgeServer {
    private final String socketPath;
    private final byte[] authToken;
    private final android.content.Context context;
    private final Object writeLock = new Object();
    private final AtomicBoolean closed = new AtomicBoolean();
    private LocalServerSocket server;
    private LocalSocket boundSocket;
    private volatile LocalSocket activeClient;
    private Thread acceptThread;

    public LocalBridgeServer(android.content.Context context, String socketPath, String authToken)
            throws IOException {
        this.context = context.getApplicationContext();
        this.socketPath = socketPath;
        this.authToken = authToken.getBytes(StandardCharsets.UTF_8);
        File socketFile = new File(socketPath);
        if (socketFile.exists() && !socketFile.delete()) {
            throw new IOException("could not delete stale bridge socket");
        }
        boundSocket = new LocalSocket(LocalSocket.SOCKET_STREAM);
        boundSocket.bind(new LocalSocketAddress(socketPath, LocalSocketAddress.Namespace.FILESYSTEM));
        try {
            Os.chmod(socketPath, 0600);
        } catch (ErrnoException exception) {
            close();
            throw new IOException("could not protect bridge socket", exception);
        }
        server = new LocalServerSocket(boundSocket.getFileDescriptor());
        acceptThread = new Thread(this::acceptLoop, "gam-bridge-accept");
        acceptThread.setDaemon(true);
        acceptThread.start();
    }

    private void acceptLoop() {
        while (!closed.get()) {
            LocalSocket client = null;
            try {
                client = server.accept();
                if (client == null) {
                    continue;
                }
                activeClient = client;
                handleClient(client);
            } catch (IOException exception) {
                if (!closed.get()) {
                    closeQuietly(client);
                }
            } finally {
                activeClient = null;
                closeQuietly(client);
            }
        }
    }

    private void handleClient(LocalSocket client) throws IOException {
        Credentials credentials = client.getPeerCredentials();
        if (credentials == null || credentials.getUid() != Process.myUid()) {
            return;
        }
        client.setSoTimeout(5000);
        InputStream input = client.getInputStream();
        OutputStream output = client.getOutputStream();
        Framing.Frame helloFrame = Framing.readFrame(input);
        if (helloFrame == null || helloFrame.payload.length != 0
                || !"hello".equals(helloFrame.header.optString("op", ""))
                || !authorized(helloFrame.header.optString("token", ""))) {
            return;
        }
        write(output, hello(helloFrame.header.opt("id")), new byte[0]);
        client.setSoTimeout(0);
        while (!closed.get()) {
            Framing.Frame frame = Framing.readFrame(input);
            if (frame == null) {
                return;
            }
            JSONObject request = frame.header;
            Object id = request.opt("id");
            String operation = request.optString("op", "");
            if ("state".equals(operation)) {
                write(output, envelope(id, state(false, request)), new byte[0]);
            } else if ("snapshot".equals(operation)) {
                write(output, envelope(id, state(true, request)), new byte[0]);
            } else if ("screenshot".equals(operation)) {
                ScreenshotReply reply = screenshot();
                write(output, envelope(id, reply.header), reply.payload);
            } else if ("action".equals(operation)) {
                GamAccessibilityService service = GamAccessibilityService.getInstance();
                JSONObject response = service == null ? error("capability_unavailable",
                        "accessibility service is not connected") : service.executeAction(request);
                put(response, "id", id);
                write(output, response, new byte[0]);
            } else if ("stop".equals(operation)) {
                GamAccessibilityService service = GamAccessibilityService.getInstance();
                if (service != null) {
                    service.stopActive();
                }
                JSONObject response = new JSONObject();
                put(response, "id", id);
                put(response, "ok", true);
                put(response, "released", true);
                write(output, response, new byte[0]);
            } else if ("close".equals(operation)) {
                JSONObject response = new JSONObject();
                put(response, "id", id);
                put(response, "ok", true);
                put(response, "reclaimed", true);
                write(output, response, new byte[0]);
                return;
            } else {
                JSONObject response = error("invalid_request", "unsupported operation");
                put(response, "id", id);
                write(output, response, new byte[0]);
            }
        }
    }

    private ScreenshotReply screenshot() {
        JSONObject before = state(false, null);
        if (before.optBoolean("locked", false)) {
            return new ScreenshotReply(withState(before, "mobile_locked"), new byte[0]);
        }
        GamAccessibilityService service = GamAccessibilityService.getInstance();
        if (service == null) {
            return new ScreenshotReply(withState(before, "capability_unavailable"), new byte[0]);
        }
        ScreenCaptureManager.CaptureOutcome capture = service.captureScreenshot(
                Framing.MAX_PAYLOAD_BYTES);
        if (capture.png == null) {
            JSONObject response = withState(before, capture.errorCode);
            if (capture.error != null) {
                put(response, "error", capture.error);
            }
            return new ScreenshotReply(response, new byte[0]);
        }
        JSONObject after = state(false, null);
        JSONObject beforeDisplay = before.optJSONObject("display");
        JSONObject afterDisplay = after.optJSONObject("display");
        if (after.optBoolean("locked", false)) {
            return new ScreenshotReply(withState(after, "mobile_locked"), new byte[0]);
        }
        boolean drift = beforeDisplay.optInt("rotation", 0) != afterDisplay.optInt("rotation", 0)
                || beforeDisplay.optInt("width", 0) != afterDisplay.optInt("width", 0)
                || beforeDisplay.optInt("height", 0) != afterDisplay.optInt("height", 0);
        if (drift || capture.width != afterDisplay.optInt("width", capture.width)
                || capture.height != afterDisplay.optInt("height", capture.height)) {
            JSONObject response = withState(after, "orientation_changed");
            put(response, "captureWidth", capture.width);
            put(response, "captureHeight", capture.height);
            return new ScreenshotReply(response, new byte[0]);
        }
        JSONObject response = withState(after, null);
        put(response, "ok", true);
        put(response, "displayId", "0");
        put(response, "width", capture.width);
        put(response, "height", capture.height);
        put(response, "rotation", afterDisplay.optInt("rotation", 0));
        put(response, "dpi", afterDisplay.optInt("dpi", 0));
        put(response, "scaleFactor", afterDisplay.optDouble("scaleFactor", 1));
        put(response, "payloadBytes", capture.png.length);
        return new ScreenshotReply(response, capture.png);
    }

    private JSONObject state(boolean includeTree, JSONObject request) {
        GamAccessibilityService service = GamAccessibilityService.getInstance();
        if (service != null) {
            return service.buildStateJson(includeTree, request);
        }
        JSONObject display = new JSONObject();
        android.util.DisplayMetrics metrics = context.getResources().getDisplayMetrics();
        put(display, "id", "0");
        put(display, "name", "Built-in Screen");
        put(display, "primary", true);
        put(display, "width", metrics.widthPixels);
        put(display, "height", metrics.heightPixels);
        put(display, "rotation", 0);
        put(display, "dpi", metrics.densityDpi);
        put(display, "scaleFactor", metrics.density);
        JSONObject result = new JSONObject();
        put(result, "uid", Process.myUid());
        put(result, "locked", false);
        put(result, "secure", false);
        put(result, "activePackage", "");
        put(result, "display", display);
        put(result, "windows", new JSONArray());
        put(result, "elements", new JSONArray());
        put(result, "elementsTruncated", false);
        put(result, "view", "");
        return result;
    }

    private static JSONObject hello(Object id) {
        JSONObject response = new JSONObject();
        put(response, "id", id);
        put(response, "ok", true);
        put(response, "workerVersion", DeviceIdentity.WORKER_VERSION);
        put(response, "uid", Process.myUid());
        put(response, "pid", Process.myPid());
        put(response, "sdkInt", Build.VERSION.SDK_INT);
        put(response, "displayId", "0");
        return response;
    }

    private static JSONObject envelope(Object id, JSONObject response) {
        put(response, "id", id);
        if (!response.has("ok")) {
            put(response, "ok", true);
        }
        return response;
    }

    private static JSONObject withState(JSONObject state, String errorCode) {
        put(state, "ok", errorCode == null);
        if (errorCode != null) {
            put(state, "errorCode", errorCode);
        }
        return state;
    }

    private static JSONObject error(String code, String message) {
        JSONObject response = new JSONObject();
        put(response, "ok", false);
        put(response, "errorCode", code);
        put(response, "error", message);
        return response;
    }

    private boolean authorized(String token) {
        return token.matches("[0-9a-fA-F]{64}") && MessageDigest.isEqual(authToken,
                token.getBytes(StandardCharsets.UTF_8));
    }

    private void write(OutputStream output, JSONObject header, byte[] payload) throws IOException {
        Framing.writeFrame(output, header, payload, writeLock);
    }

    public synchronized void close() {
        if (!closed.compareAndSet(false, true)) {
            return;
        }
        closeQuietly(activeClient);
        closeQuietly(server);
        closeQuietly(boundSocket);
        File socket = new File(socketPath);
        if (socket.exists()) {
            socket.delete();
        }
    }

    private static void closeQuietly(java.io.Closeable closeable) {
        if (closeable != null) {
            try {
                closeable.close();
            } catch (IOException ignored) {
            }
        }
    }

    private static final class ScreenshotReply {
        final JSONObject header;
        final byte[] payload;

        ScreenshotReply(JSONObject header, byte[] payload) {
            this.header = header;
            this.payload = payload;
        }
    }

    private static void put(JSONObject object, String key, Object value) {
        try {
            object.put(key, value);
        } catch (JSONException exception) {
            throw new IllegalStateException(exception);
        }
    }
}
