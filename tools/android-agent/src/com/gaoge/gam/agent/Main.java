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

package com.gaoge.gam.agent;

import android.app.UiAutomation;
import android.net.Credentials;
import android.net.LocalServerSocket;
import android.net.LocalSocket;
import android.os.Build;
import android.os.HandlerThread;
import android.os.Looper;
import android.os.Process;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.io.PrintStream;
import java.lang.reflect.Constructor;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.Arrays;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.ThreadFactory;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicReference;
import java.util.regex.Pattern;

/** Entry point and authenticated local-socket protocol dispatcher. */
public final class Main {
    static final String VERSION = "android-agent-2";
    private static final int SHELL_UID = 2000;
    private static final int ROOT_UID = 0;
    private static final long AUTH_TIMEOUT_MS = 5000L;
    private static final long ACCEPT_TIMEOUT_MS = 10000L;
    private static final Pattern SOCKET_PATTERN =
            Pattern.compile("^gam-agent-[a-f0-9]{32,64}$");
    private static final Pattern TOKEN_PATTERN = Pattern.compile("^[a-f0-9]{64}$");

    private Main() {
    }

    public static void main(String[] args) {
        PrintStream realStdout = System.out;
        if (realStdout == null) {
            realStdout = new PrintStream(new NullOutputStream(), true);
        }
        System.setOut(new PrintStream(new NullOutputStream(), true));
        System.setErr(new PrintStream(new NullOutputStream(), true));

        int exitCode;
        try {
            exitCode = run(args, realStdout);
        } catch (Throwable ignored) {
            exitCode = 2;
        }
        System.exit(exitCode);
    }

    private static int run(String[] args, PrintStream readyOutput) {
        ParsedArgs parsed = parseArgs(args);
        if (parsed == null) {
            return 2;
        }

        int uid = Process.myUid();
        if ("shell".equals(parsed.mode)) {
            if (uid != SHELL_UID || uid == ROOT_UID || uid >= 10000) {
                return 2;
            }
        } else if ("root".equals(parsed.mode)) {
            if (uid != ROOT_UID) {
                return 2;
            }
        } else {
            return 2;
        }

        String token = readAuthToken();
        if (token == null) {
            return 2;
        }
        byte[] tokenBytes = token.getBytes(StandardCharsets.UTF_8);
        LocalServerSocket server = null;
        LocalSocket client = null;
        UiAutomationSession automationSession = null;
        VirtualDisplayHost virtualDisplayHost = null;
        boolean readySent = false;
        try {
            prepareMainLooper();
            if (parsed.displayWidth > 0) {
                try {
                    virtualDisplayHost = new VirtualDisplayHost(parsed.displayWidth,
                            parsed.displayHeight, parsed.displayDpi);
                } catch (Throwable ignored) {
                    return 3;
                }
            }
            int targetDisplayId = virtualDisplayHost == null
                    ? 0 : virtualDisplayHost.getDisplayId();
            server = new LocalServerSocket(parsed.socketName);
            readyOutput.println("READY pid=" + Process.myPid() + " uid=" + uid
                    + " version=" + VERSION + " sdk=" + Build.VERSION.SDK_INT
                    + (targetDisplayId == 0 ? "" : " displayId=" + targetDisplayId));
            readyOutput.flush();
            readySent = true;

            client = awaitAuthorizedClient(server, tokenBytes);
            if (client == null) {
                return 1;
            }

            InputStream input = client.getInputStream();
            OutputStream output = client.getOutputStream();
            Object writeLock = new Object();
            JSONObject hello = new JSONObject();
            put(hello, "id", authorizedRequestId.get());
            put(hello, "ok", true);
            put(hello, "workerVersion", VERSION);
            put(hello, "uid", uid);
            put(hello, "pid", Process.myPid());
            put(hello, "sdkInt", Build.VERSION.SDK_INT);
            put(hello, "displayId", Integer.toString(targetDisplayId));
            Framing.writeFrame(output, hello, new byte[0], writeLock);

            automationSession = connectUiAutomation();
            DeviceState deviceState = new DeviceState(automationSession.automation,
                    automationSession.connected, automationSession.diagnostics, uid,
                    targetDisplayId, virtualDisplayHost);
            TreeInspector treeInspector = new TreeInspector(automationSession.automation,
                    automationSession.connected, targetDisplayId);
            InputInjector inputInjector = new InputInjector(automationSession.automation,
                    automationSession.connected, treeInspector, uid, targetDisplayId);
            DisplayCapture displayCapture = new DisplayCapture(automationSession.automation,
                    automationSession.connected, virtualDisplayHost, targetDisplayId);
            serveClient(client, input, output, writeLock, deviceState, treeInspector,
                    inputInjector, displayCapture, automationSession, virtualDisplayHost);
            return 0;
        } catch (Throwable ignored) {
            return readySent ? 0 : 2;
        } finally {
            if (virtualDisplayHost != null) {
                virtualDisplayHost.close();
            }
            if (automationSession != null) {
                automationSession.close();
            }
            closeQuietly(client);
            closeQuietly(server);
            Arrays.fill(tokenBytes, (byte) 0);
        }
    }

    /* The authenticated hello id is set by the accept thread before it wakes the main thread. */
    private static final AtomicReference<Object> authorizedRequestId =
            new AtomicReference<Object>();

    private static void serveClient(LocalSocket client, InputStream input, OutputStream output,
            Object writeLock, DeviceState deviceState, TreeInspector treeInspector,
            InputInjector inputInjector, DisplayCapture displayCapture,
            UiAutomationSession automationSession, VirtualDisplayHost virtualDisplayHost) {
        final AtomicBoolean closing = new AtomicBoolean(false);
        final AtomicBoolean workerBusy = new AtomicBoolean(false);
        ExecutorService workerExecutor = Executors.newSingleThreadExecutor(new ThreadFactory() {
            @Override
            public Thread newThread(Runnable runnable) {
                Thread thread = new Thread(runnable, "gam-agent-worker");
                thread.setDaemon(true);
                return thread;
            }
        });
        try {
            while (!closing.get()) {
                Framing.Frame frame;
                try {
                    frame = Framing.readFrame(input);
                } catch (IOException e) {
                    break;
                }
                if (frame == null) {
                    break;
                }

                JSONObject request = frame.header;
                Object requestId = requestId(request);
                if (requestId == null) {
                    break;
                }
                String operation = stringValue(request, "op");
                if (operation == null) {
                    writeSafely(output, writeLock, errorReply(requestId, "invalid_request",
                            "op is required"));
                    continue;
                }
                if (frame.payload.length != 0) {
                    writeSafely(output, writeLock, errorReply(requestId, "invalid_request",
                            "request payloads are not supported"));
                    continue;
                }
                if ("hello".equals(operation)) {
                    writeSafely(output, writeLock, errorReply(requestId, "invalid_request",
                            "hello is only valid during handshake"));
                    continue;
                }
                if ("stop".equals(operation)) {
                    InputInjector.StopResult stopResult = inputInjector.requestStop();
                    JSONObject response = new JSONObject();
                    put(response, "id", requestId);
                    if (stopResult.idle) {
                        put(response, "ok", true);
                        put(response, "released", true);
                    } else {
                        put(response, "ok", false);
                        put(response, "errorCode", "stop_timeout");
                        put(response, "released", false);
                    }
                    if (!writeSafely(output, writeLock, response)) {
                        break;
                    }
                    continue;
                }
                if ("close".equals(operation)) {
                    InputInjector.StopResult stopResult = inputInjector.requestStop();
                    closing.set(true);
                    workerExecutor.shutdownNow();
                    awaitWorker(workerExecutor, 4000L);
                    treeInspector.clearCache();
                    if (virtualDisplayHost != null) {
                        virtualDisplayHost.close();
                    }
                    automationSession.close();
                    JSONObject response = new JSONObject();
                    put(response, "id", requestId);
                    put(response, "ok", stopResult.idle);
                    put(response, "reclaimed", stopResult.idle);
                    if (!stopResult.idle) {
                        put(response, "errorCode", "stop_timeout");
                    }
                    writeSafely(output, writeLock, response);
                    break;
                }

                if (!"state".equals(operation) && !"screenshot".equals(operation)
                        && !"snapshot".equals(operation) && !"action".equals(operation)) {
                    writeSafely(output, writeLock, errorReply(requestId, "invalid_request",
                            "unsupported operation"));
                    continue;
                }
                if (!workerBusy.compareAndSet(false, true)) {
                    writeSafely(output, writeLock, errorReply(requestId, "busy", "worker is busy"));
                    continue;
                }
                final JSONObject workerRequest = request;
                final Object workerRequestId = requestId;
                final String workerOperation = operation;
                final long actionEpoch = "action".equals(operation)
                        ? inputInjector.currentEpoch() : 0L;
                try {
                    workerExecutor.submit(new Runnable() {
                        @Override
                        public void run() {
                            try {
                                Response response = dispatchWorker(workerOperation, workerRequestId,
                                        workerRequest, actionEpoch, deviceState, treeInspector,
                                        inputInjector, displayCapture);
                                if (!closing.get()) {
                                    writeSafely(output, writeLock, response.header, response.payload);
                                }
                            } catch (Throwable ignored) {
                                if (!closing.get()) {
                                    writeSafely(output, writeLock, errorReply(workerRequestId,
                                            "internal_error", "worker operation failed"));
                                }
                            } finally {
                                workerBusy.set(false);
                            }
                        }
                    });
                } catch (RuntimeException e) {
                    workerBusy.set(false);
                    writeSafely(output, writeLock, errorReply(requestId, "busy",
                            "worker is unavailable"));
                }
            }
        } finally {
            closing.set(true);
            inputInjector.requestStop();
            treeInspector.clearCache();
            workerExecutor.shutdownNow();
            awaitWorker(workerExecutor, 4000L);
        }
    }

    private static Response dispatchWorker(String operation, Object requestId, JSONObject request,
            long actionEpoch, DeviceState deviceState, TreeInspector treeInspector,
            InputInjector inputInjector, DisplayCapture displayCapture) {
        if ("state".equals(operation)) {
            return stateResponse(requestId, deviceState.refresh());
        }
        if ("screenshot".equals(operation)) {
            return screenshotResponse(requestId, request, deviceState, displayCapture);
        }
        if ("snapshot".equals(operation)) {
            return snapshotResponse(requestId, request, deviceState, treeInspector);
        }
        return actionResponse(requestId, request, actionEpoch, deviceState, inputInjector);
    }

    private static Response stateResponse(Object requestId, DeviceState.Snapshot snapshot) {
        JSONObject response = stateFields(requestId, snapshot, true);
        put(response, "ok", true);
        return new Response(response, new byte[0]);
    }

    private static Response screenshotResponse(Object requestId, JSONObject request,
            DeviceState deviceState, DisplayCapture displayCapture) {
        String displayId = stringValue(request, "displayId");
        String targetDisplayId = Integer.toString(deviceState.targetDisplayId());
        if (!targetDisplayId.equals(displayId)) {
            return new Response(errorReply(requestId, "invalid_request",
                    "only displayId " + targetDisplayId + " is supported"), new byte[0]);
        }
        DeviceState.Snapshot before = deviceState.refresh();
        if (before.locked) {
            return new Response(errorWithState(requestId, "mobile_locked", before), new byte[0]);
        }
        if (before.secure) {
            return new Response(errorWithState(requestId, "secure_window_blocked", before),
                    new byte[0]);
        }
        DisplayCapture.CaptureResult capture = displayCapture.capture();
        if (capture.png == null) {
            JSONObject response = errorWithState(requestId,
                    capture.errorCode == null ? "capture_failed" : capture.errorCode, before);
            if (capture.error != null) {
                put(response, "error", capture.error);
            }
            return new Response(response, new byte[0]);
        }
        DeviceState.Snapshot after = deviceState.refresh();
        if (after.locked) {
            return new Response(errorWithState(requestId, "mobile_locked", after), new byte[0]);
        }
        if (after.secure) {
            return new Response(errorWithState(requestId, "secure_window_blocked", after),
                    new byte[0]);
        }
        boolean orientationChanged = before.display.rotation != after.display.rotation;
        boolean dimensionsChanged = before.display.width > 0 && before.display.height > 0
                && after.display.width > 0 && after.display.height > 0
                && (before.display.width != after.display.width
                        || before.display.height != after.display.height);
        boolean captureDimensionsMismatch = after.display.width > 0 && after.display.height > 0
                && (capture.width != after.display.width || capture.height != after.display.height);
        if (orientationChanged || dimensionsChanged || captureDimensionsMismatch) {
            JSONObject response = errorWithState(requestId, "orientation_changed", after);
            put(response, "captureWidth", capture.width);
            put(response, "captureHeight", capture.height);
            return new Response(response, new byte[0]);
        }

        JSONObject response = stateFields(requestId, after, false);
        put(response, "ok", true);
        put(response, "displayId", displayId);
        put(response, "width", capture.width);
        put(response, "height", capture.height);
        put(response, "rotation", after.display.rotation);
        put(response, "dpi", after.display.dpi);
        put(response, "scaleFactor", after.display.scaleFactor);
        put(response, "view", after.view);
        put(response, "payloadBytes", capture.png.length);
        return new Response(response, capture.png);
    }

    private static Response snapshotResponse(Object requestId, JSONObject request,
            DeviceState deviceState, TreeInspector treeInspector) {
        DeviceState.Snapshot snapshot = deviceState.refresh();
        boolean includeTree = booleanValue(request, "includeTree", false);
        if (snapshot.locked) {
            treeInspector.clearCache();
            JSONObject response = stateFields(requestId, snapshot, false);
            put(response, "ok", true);
            put(response, "windows", new JSONArray());
            put(response, "elements", new JSONArray());
            put(response, "elementsTruncated", false);
            put(response, "locked", true);
            return new Response(response, new byte[0]);
        }
        if (!includeTree) {
            treeInspector.clearCache();
            JSONObject response = stateFields(requestId, snapshot, false);
            put(response, "ok", true);
            put(response, "elements", new JSONArray());
            put(response, "elementsTruncated", false);
            return new Response(response, new byte[0]);
        }

        String windowId = stringValue(request, "windowId");
        if (windowId == null) {
            return new Response(errorWithState(requestId, "invalid_request", snapshot), new byte[0]);
        }
        TreeInspector.SnapshotResult tree = treeInspector.snapshot(windowId,
                stringOrEmpty(request, "role"), stringOrEmpty(request, "name"),
                stringOrEmpty(request, "automationId"), integerOrDefault(request, "maxDepth", 6),
                integerOrDefault(request, "maxElements", 120));
        if (!tree.ok) {
            JSONObject response = errorWithState(requestId, tree.errorCode, snapshot);
            if (tree.error != null) {
                put(response, "error", tree.error);
            }
            return new Response(response, new byte[0]);
        }
        JSONObject response = stateFields(requestId, snapshot, false);
        put(response, "ok", true);
        put(response, "elements", tree.elements);
        put(response, "elementsTruncated", tree.elementsTruncated);
        return new Response(response, new byte[0]);
    }

    private static Response actionResponse(Object requestId, JSONObject request, long actionEpoch,
            DeviceState deviceState, InputInjector inputInjector) {
        DeviceState.Snapshot before = deviceState.refresh();
        if (before.locked) {
            return actionEnvelope(requestId, before, InputInjector.Result.failure("none",
                    "mobile_locked", false, false, false, "device is locked"));
        }
        String expectedView = stringValue(request, "expectedView");
        if (expectedView != null && expectedView.length() > 0
                && !expectedView.equals(before.view)) {
            return actionEnvelope(requestId, before, InputInjector.Result.failure("none",
                    "stale_view", false, false, false, "view has changed"));
        }
        InputInjector.Result result = inputInjector.execute(request, actionEpoch);
        DeviceState.Snapshot after = deviceState.refresh();
        return actionEnvelope(requestId, after, result);
    }

    private static Response actionEnvelope(Object requestId, DeviceState.Snapshot snapshot,
            InputInjector.Result result) {
        JSONObject response = new JSONObject();
        put(response, "id", requestId);
        put(response, "ok", result.ok);
        put(response, "method", result.method == null ? "none" : result.method);
        put(response, "delivered", result.delivered);
        put(response, "effectReadBack", result.effectReadBack);
        put(response, "displayId", Integer.toString(snapshot.display.id));
        put(response, "width", snapshot.display.width);
        put(response, "height", snapshot.display.height);
        put(response, "rotation", snapshot.display.rotation);
        put(response, "locked", snapshot.locked);
        put(response, "secure", snapshot.secure);
        put(response, "activePackage", snapshot.activePackage);
        put(response, "view", snapshot.view);
        if (result.cancelled) {
            put(response, "cancelled", true);
        }
        if (!result.ok && result.errorCode != null) {
            put(response, "errorCode", result.errorCode);
        }
        if (result.error != null && result.error.length() > 0) {
            put(response, "error", result.error);
        }
        return new Response(response, new byte[0]);
    }

    private static JSONObject stateFields(Object requestId, DeviceState.Snapshot snapshot,
            boolean includeCapabilities) {
        JSONObject response = new JSONObject();
        put(response, "id", requestId);
        put(response, "uid", snapshot.uid);
        put(response, "locked", snapshot.locked);
        put(response, "secure", snapshot.secure);
        put(response, "activePackage", snapshot.activePackage);
        put(response, "activeActivity", snapshot.activeActivity);
        put(response, "view", snapshot.view);
        put(response, "display", snapshot.display.toJson());
        JSONArray windows = new JSONArray();
        for (DeviceState.WindowRecord window : snapshot.windows) {
            windows.put(window.toJson());
        }
        put(response, "windows", windows);
        if (includeCapabilities) {
            JSONObject capabilities = new JSONObject();
            put(capabilities, "screenshot", true);
            put(capabilities, "tree", snapshot.automationConnected);
            put(capabilities, "input", snapshot.automationConnected);
            put(response, "capabilities", capabilities);
        }
        JSONObject diagnostics = new JSONObject();
        put(diagnostics, "uiAutomationConnected", snapshot.automationConnected);
        if (snapshot.diagnostics.length() > 0) {
            put(diagnostics, "details", snapshot.diagnostics);
        }
        put(response, "diagnostics", diagnostics);
        return response;
    }

    private static JSONObject errorWithState(Object requestId, String errorCode,
            DeviceState.Snapshot snapshot) {
        JSONObject response = stateFields(requestId, snapshot, false);
        put(response, "ok", false);
        put(response, "errorCode", errorCode == null ? "internal_error" : errorCode);
        return response;
    }

    private static JSONObject errorReply(Object requestId, String errorCode, String error) {
        JSONObject response = new JSONObject();
        put(response, "id", requestId);
        put(response, "ok", false);
        put(response, "errorCode", errorCode);
        if (error != null && error.length() > 0) {
            put(response, "error", error);
        }
        return response;
    }

    private static boolean writeSafely(OutputStream output, Object writeLock, JSONObject header) {
        return writeSafely(output, writeLock, header, new byte[0]);
    }

    private static boolean writeSafely(OutputStream output, Object writeLock, JSONObject header,
            byte[] payload) {
        try {
            Framing.writeFrame(output, header, payload, writeLock);
            return true;
        } catch (IOException ignored) {
            return false;
        }
    }

    private static ParsedArgs parseArgs(String[] args) {
        if (args == null) {
            return null;
        }
        String mode = null;
        String socketName = null;
        Integer displayWidth = null;
        Integer displayHeight = null;
        Integer displayDpi = null;
        for (String arg : args) {
            if (arg != null && arg.startsWith("--mode=")) {
                if (mode != null) {
                    return null;
                }
                mode = arg.substring("--mode=".length());
            } else if (arg != null && arg.startsWith("--socket=")) {
                if (socketName != null) {
                    return null;
                }
                socketName = arg.substring("--socket=".length());
            } else if (arg != null && arg.startsWith("--display-width=")) {
                if (displayWidth != null) {
                    return null;
                }
                displayWidth = parseDisplayArgument(arg.substring("--display-width=".length()),
                        240, 4096);
                if (displayWidth == null) {
                    return null;
                }
            } else if (arg != null && arg.startsWith("--display-height=")) {
                if (displayHeight != null) {
                    return null;
                }
                displayHeight = parseDisplayArgument(arg.substring("--display-height=".length()),
                        240, 4096);
                if (displayHeight == null) {
                    return null;
                }
            } else if (arg != null && arg.startsWith("--display-dpi=")) {
                if (displayDpi != null) {
                    return null;
                }
                displayDpi = parseDisplayArgument(arg.substring("--display-dpi=".length()),
                        120, 640);
                if (displayDpi == null) {
                    return null;
                }
            } else {
                return null;
            }
        }
        if ((mode == null) || (socketName == null) || !SOCKET_PATTERN.matcher(socketName).matches()) {
            return null;
        }
        if ((displayWidth == null) != (displayHeight == null)
                || (displayWidth == null) != (displayDpi == null)) {
            return null;
        }
        return new ParsedArgs(mode, socketName,
                displayWidth == null ? 0 : displayWidth,
                displayHeight == null ? 0 : displayHeight,
                displayDpi == null ? 0 : displayDpi);
    }

    private static Integer parseDisplayArgument(String value, int minimum, int maximum) {
        try {
            int parsed = Integer.parseInt(value);
            return parsed >= minimum && parsed <= maximum ? parsed : null;
        } catch (NumberFormatException e) {
            return null;
        }
    }

    private static String readAuthToken() {
        final AtomicReference<String> value = new AtomicReference<String>();
        Thread reader = new Thread(new Runnable() {
            @Override
            public void run() {
                try {
                    BufferedReader input = new BufferedReader(new InputStreamReader(System.in,
                            StandardCharsets.UTF_8));
                    value.set(input.readLine());
                } catch (Throwable ignored) {
                    value.set(null);
                }
            }
        }, "gam-auth-reader");
        reader.setDaemon(true);
        reader.start();
        try {
            reader.join(AUTH_TIMEOUT_MS);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            return null;
        }
        if (reader.isAlive()) {
            return null;
        }
        String token = value.get();
        if (token == null) {
            return null;
        }
        token = token.trim();
        return TOKEN_PATTERN.matcher(token).matches() ? token : null;
    }

    private static LocalSocket awaitAuthorizedClient(final LocalServerSocket server,
            final byte[] expectedToken) throws InterruptedException {
        final AtomicReference<LocalSocket> authorized = new AtomicReference<LocalSocket>();
        final CountDownLatch completed = new CountDownLatch(1);
        Thread acceptThread = new Thread(new Runnable() {
            @Override
            public void run() {
                try {
                    while (true) {
                        LocalSocket candidate;
                        try {
                            candidate = server.accept();
                        } catch (IOException e) {
                            return;
                        }
                        if (candidate == null) {
                            continue;
                        }
                        boolean accepted = false;
                        try {
                            Credentials credentials = candidate.getPeerCredentials();
                            if (credentials == null || (credentials.getUid() != SHELL_UID
                                    && credentials.getUid() != ROOT_UID)) {
                                continue;
                            }
                            candidate.setSoTimeout(5000);
                            Framing.Frame frame = Framing.readFrame(candidate.getInputStream());
                            if (frame == null || frame.payload.length != 0) {
                                continue;
                            }
                            JSONObject hello = frame.header;
                            if (!"hello".equals(stringValue(hello, "op"))) {
                                continue;
                            }
                            Object requestId = requestId(hello);
                            String suppliedToken = stringValue(hello, "token");
                            if (requestId == null || suppliedToken == null
                                    || !TOKEN_PATTERN.matcher(suppliedToken).matches()) {
                                continue;
                            }
                            byte[] suppliedBytes = suppliedToken.getBytes(StandardCharsets.UTF_8);
                            boolean tokenMatches = MessageDigest.isEqual(expectedToken, suppliedBytes);
                            Arrays.fill(suppliedBytes, (byte) 0);
                            if (!tokenMatches) {
                                continue;
                            }
                            candidate.setSoTimeout(0);
                            try {
                                server.close();
                            } catch (IOException ignored) {
                                // The server is no longer needed after this authorization.
                            }
                            authorizedRequestId.set(requestId);
                            authorized.set(candidate);
                            accepted = true;
                            completed.countDown();
                            return;
                        } catch (Throwable ignored) {
                            // Reject this client and continue until the main deadline.
                        } finally {
                            if (!accepted) {
                                closeQuietly(candidate);
                            }
                        }
                    }
                } finally {
                    completed.countDown();
                }
            }
        }, "gam-accept");
        acceptThread.setDaemon(true);
        acceptThread.start();
        if (!completed.await(ACCEPT_TIMEOUT_MS, TimeUnit.MILLISECONDS)) {
            closeQuietly(server);
            return null;
        }
        return authorized.get();
    }

    private static UiAutomationSession connectUiAutomation() {
        HandlerThread handlerThread = new HandlerThread("gam-uia");
        handlerThread.start();
        StringBuilder diagnostics = new StringBuilder();
        try {
            Class<?> connectionClass = Class.forName("android.app.UiAutomationConnection");
            Constructor<?> connectionConstructor = connectionClass.getDeclaredConstructor();
            makeAccessible(connectionConstructor);
            Object connection = connectionConstructor.newInstance();
            Constructor<?> uiConstructor = null;
            for (Constructor<?> constructor : UiAutomation.class.getDeclaredConstructors()) {
                Class<?>[] parameters = constructor.getParameterTypes();
                if (parameters.length == 2 && Looper.class.isAssignableFrom(parameters[0])) {
                    uiConstructor = constructor;
                    break;
                }
            }
            if (uiConstructor == null) {
                throw new IllegalStateException("UiAutomation constructor is unavailable");
            }
            makeAccessible(uiConstructor);
            UiAutomation automation = (UiAutomation) uiConstructor.newInstance(
                    handlerThread.getLooper(), connection);
            boolean connected = invokeConnect(automation, diagnostics);
            if (connected) {
                try {
                    android.accessibilityservice.AccessibilityServiceInfo info =
                            automation.getServiceInfo();
                    if (info != null) {
                        info.flags |= android.accessibilityservice.AccessibilityServiceInfo
                                .FLAG_RETRIEVE_INTERACTIVE_WINDOWS;
                        automation.setServiceInfo(info);
                    }
                } catch (Throwable e) {
                    appendDiagnostic(diagnostics, "UiAutomation.setServiceInfo: " + safeMessage(e));
                }
            }
            return new UiAutomationSession(handlerThread, automation, connected,
                    diagnostics.toString());
        } catch (Throwable e) {
            appendDiagnostic(diagnostics, "UiAutomation setup: " + safeMessage(e));
            return new UiAutomationSession(handlerThread, null, false, diagnostics.toString());
        }
    }

    private static boolean invokeConnect(UiAutomation automation, StringBuilder diagnostics) {
        Method flagged = findMethod(automation.getClass(), "connect", 1);
        if (flagged != null) {
            try {
                makeAccessible(flagged);
                flagged.invoke(automation, UiAutomation.FLAG_DONT_SUPPRESS_ACCESSIBILITY_SERVICES);
                return true;
            } catch (Throwable e) {
                appendDiagnostic(diagnostics, "UiAutomation.connect(flags): " + safeMessage(e));
            }
        } else {
            appendDiagnostic(diagnostics, "UiAutomation.connect(flags) is unavailable");
        }
        Method noArgument = findMethod(automation.getClass(), "connect", 0);
        if (noArgument != null) {
            try {
                makeAccessible(noArgument);
                noArgument.invoke(automation);
                return true;
            } catch (Throwable e) {
                appendDiagnostic(diagnostics, "UiAutomation.connect(): " + safeMessage(e));
            }
        } else {
            appendDiagnostic(diagnostics, "UiAutomation.connect() is unavailable");
        }
        return false;
    }

    private static void prepareMainLooper() {
        if (Looper.myLooper() == null) {
            try {
                Looper.prepareMainLooper();
            } catch (Throwable ignored) {
                // Reflection-backed framework operations will report their own diagnostics.
            }
        }
    }

    private static void awaitWorker(ExecutorService workerExecutor, long timeoutMs) {
        try {
            workerExecutor.awaitTermination(timeoutMs, TimeUnit.MILLISECONDS);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
    }

    private static void closeQuietly(java.io.Closeable closeable) {
        if (closeable != null) {
            try {
                closeable.close();
            } catch (IOException ignored) {
                // Nothing to do.
            }
        }
    }

    private static Object requestId(JSONObject request) {
        Object value = request.opt("id");
        if (value == null || value == JSONObject.NULL) {
            return null;
        }
        return value instanceof String || value instanceof Number || value instanceof Boolean
                ? value : null;
    }

    private static String stringValue(JSONObject object, String key) {
        Object value = object.opt(key);
        return value instanceof String ? (String) value : null;
    }

    private static String stringOrEmpty(JSONObject object, String key) {
        String value = stringValue(object, key);
        return value == null ? "" : value;
    }

    private static int integerOrDefault(JSONObject object, String key, int fallback) {
        Object value = object.opt(key);
        if (value instanceof Integer || value instanceof Short || value instanceof Byte) {
            return ((Number) value).intValue();
        }
        if (value instanceof Long) {
            long number = (Long) value;
            if (number >= Integer.MIN_VALUE && number <= Integer.MAX_VALUE) {
                return (int) number;
            }
        }
        return fallback;
    }

    private static boolean booleanValue(JSONObject object, String key, boolean fallback) {
        Object value = object.opt(key);
        return value instanceof Boolean ? (Boolean) value : fallback;
    }

    private static void makeAccessible(Constructor<?> constructor) {
        try {
            constructor.setAccessible(true);
        } catch (Throwable ignored) {
            // Public framework constructors remain usable without this call.
        }
    }

    private static void makeAccessible(Method method) {
        try {
            method.setAccessible(true);
        } catch (Throwable ignored) {
            // Public framework methods remain usable without this call.
        }
    }

    private static Method findMethod(Class<?> type, String name, int parameterCount) {
        for (Method method : type.getDeclaredMethods()) {
            if (name.equals(method.getName()) && method.getParameterTypes().length == parameterCount) {
                return method;
            }
        }
        for (Method method : type.getMethods()) {
            if (name.equals(method.getName()) && method.getParameterTypes().length == parameterCount) {
                return method;
            }
        }
        return null;
    }

    private static String safeMessage(Throwable throwable) {
        Throwable current = throwable;
        if (current instanceof InvocationTargetException
                && ((InvocationTargetException) current).getCause() != null) {
            current = ((InvocationTargetException) current).getCause();
        }
        String message = current.getClass().getSimpleName();
        if (current.getMessage() != null && current.getMessage().length() > 0) {
            message += ": " + current.getMessage();
        }
        message = message.replace('\n', ' ').replace('\r', ' ');
        return message.length() > 256 ? message.substring(0, 256) : message;
    }

    private static void appendDiagnostic(StringBuilder diagnostics, String value) {
        if (value == null || value.length() == 0) {
            return;
        }
        if (diagnostics.length() > 0) {
            diagnostics.append("; ");
        }
        diagnostics.append(value);
    }

    private static void put(JSONObject object, String key, Object value) {
        try {
            object.put(key, value);
        } catch (JSONException e) {
            throw new IllegalStateException(e);
        }
    }

    private static final class ParsedArgs {
        final String mode;
        final String socketName;
        final int displayWidth;
        final int displayHeight;
        final int displayDpi;

        ParsedArgs(String mode, String socketName, int displayWidth, int displayHeight,
                int displayDpi) {
            this.mode = mode;
            this.socketName = socketName;
            this.displayWidth = displayWidth;
            this.displayHeight = displayHeight;
            this.displayDpi = displayDpi;
        }
    }

    private static final class Response {
        final JSONObject header;
        final byte[] payload;

        Response(JSONObject header, byte[] payload) {
            this.header = header;
            this.payload = payload;
        }
    }

    private static final class UiAutomationSession {
        final HandlerThread handlerThread;
        final UiAutomation automation;
        final boolean connected;
        final String diagnostics;
        private boolean closed;

        UiAutomationSession(HandlerThread handlerThread, UiAutomation automation,
                boolean connected, String diagnostics) {
            this.handlerThread = handlerThread;
            this.automation = automation;
            this.connected = connected;
            this.diagnostics = diagnostics == null ? "" : diagnostics;
        }

        synchronized void close() {
            if (closed) {
                return;
            }
            closed = true;
            if (automation != null) {
                Method disconnect = findMethod(automation.getClass(), "disconnect", 0);
                if (disconnect != null) {
                    try {
                        makeAccessible(disconnect);
                        disconnect.invoke(automation);
                    } catch (Throwable ignored) {
                        // Cleanup is best effort after the socket has closed.
                    }
                }
            }
            if (handlerThread != null) {
                try {
                    handlerThread.quitSafely();
                } catch (Throwable ignored) {
                    handlerThread.quit();
                }
                try {
                    handlerThread.join(1000L);
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                }
            }
        }
    }

    private static final class NullOutputStream extends java.io.OutputStream {
        @Override
        public void write(int value) {
            // Deliberately discard framework output.
        }
    }
}
