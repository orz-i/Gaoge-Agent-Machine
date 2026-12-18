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

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.media.projection.MediaProjectionManager;
import android.os.Build;
import android.os.IBinder;
import android.os.Process;
import android.content.pm.ServiceInfo;

import org.json.JSONException;
import org.json.JSONObject;

import java.io.IOException;
import java.security.SecureRandom;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/** Foreground owner for the native node and private local bridge. */
public final class GamNodeService extends Service {
    public static final String ACTION_START = "com.gaoge.gam.node.action.START";
    public static final String ACTION_STOP = "com.gaoge.gam.node.action.STOP";
    public static final String ACTION_BROADCAST_STATUS = "com.gaoge.gam.node.action.STATUS";
    public static final String EXTRA_ALLOW_INSECURE_HTTP = "allow_insecure_http";

    private static final String ACTION_PROJECTION = "com.gaoge.gam.node.action.PROJECTION";
    private static final String EXTRA_PROJECTION_RESULT = "projection_result";
    private static final String EXTRA_PROJECTION_DATA = "projection_data";
    private static final String EXTRA_PROJECTION_WIDTH = "projection_width";
    private static final String EXTRA_PROJECTION_HEIGHT = "projection_height";
    private static final String EXTRA_PROJECTION_DPI = "projection_dpi";
    private static final String CHANNEL_ID = "gam_node";
    private static final int NOTIFICATION_ID = 4101;

    private final ExecutorService executor = Executors.newSingleThreadExecutor(runnable -> {
        Thread thread = new Thread(runnable, "gam-node-worker");
        thread.setDaemon(true);
        return thread;
    });
    private final SecureRandom random = new SecureRandom();
    private volatile LocalBridgeServer bridgeServer;
    private volatile boolean nodeRunning;
    private volatile boolean stopping;

    public static void startNode(Context context, boolean allowInsecureHttp) {
        Intent intent = new Intent(context, GamNodeService.class).setAction(ACTION_START)
                .putExtra(EXTRA_ALLOW_INSECURE_HTTP, allowInsecureHttp);
        startServiceCompat(context, intent);
    }

    public static void stopNode(Context context) {
        context.stopService(new Intent(context, GamNodeService.class));
    }

    public static void startWithProjection(Context context, int resultCode, Intent data,
            int width, int height, int dpi) {
        Intent intent = new Intent(context, GamNodeService.class).setAction(ACTION_PROJECTION)
                .putExtra(EXTRA_PROJECTION_RESULT, resultCode)
                .putExtra(EXTRA_PROJECTION_DATA, data)
                .putExtra(EXTRA_PROJECTION_WIDTH, width)
                .putExtra(EXTRA_PROJECTION_HEIGHT, height)
                .putExtra(EXTRA_PROJECTION_DPI, dpi);
        startServiceCompat(context, intent);
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        String action = intent == null ? ACTION_START : intent.getAction();
        if (ACTION_STOP.equals(action)) {
            stopNodeInternal();
            return START_NOT_STICKY;
        }
        boolean projection = ACTION_PROJECTION.equals(action);
        startForegroundFor(projection);
        if (projection) {
            attachProjection(intent);
        } else if (!nodeRunning) {
            boolean allowHttp = intent != null && intent.getBooleanExtra(EXTRA_ALLOW_INSECURE_HTTP, false);
            startNodeInternal(allowHttp);
        }
        return START_STICKY;
    }

    @Override
    public void onDestroy() {
        stopNodeInternal();
        executor.shutdownNow();
        super.onDestroy();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }

    private void startNodeInternal(boolean allowInsecureHttp) {
        if (nodeRunning || stopping) {
            return;
        }
        executor.execute(() -> {
            try {
                String dataDir = DeviceIdentity.dataDir(this);
                String authToken = randomToken();
                LocalBridgeServer server = new LocalBridgeServer(this, dataDir + "/b.sock", authToken);
                bridgeServer = server;
                JSONObject identity = DeviceIdentity.buildIdentityJson(this);
                JSONObject config = new JSONObject();
                put(config, "dataDir", dataDir);
                put(config, "identity", identity);
                put(config, "socketNetwork", "unix");
                put(config, "socketAddress", dataDir + "/b.sock");
                put(config, "authToken", authToken);
                put(config, "allowInsecureHttp", allowInsecureHttp);
                put(config, "readiness", readiness());
                String nativeResult = NativeNode.nativeStart(config.toString());
                if (nativeResult == null) {
                    throw new IOException("native node returned no status");
                }
                JSONObject startEnvelope = new JSONObject(nativeResult);
                if (!startEnvelope.optBoolean("ok", false)) {
                    throw new IOException(startEnvelope.optString("error", "native node failed to start"));
                }
                nodeRunning = true;
                GamAccessibilityService.setStatusListener(this::updateReadiness);
                broadcastStatus();
                updateNotification("GAM 节点运行中");
            } catch (Exception exception) {
                LocalBridgeServer server = bridgeServer;
                bridgeServer = null;
                if (server != null) {
                    server.close();
                }
                nodeRunning = false;
                updateNotification("GAM 节点启动失败");
                broadcastStatus();
            }
        });
    }

    private void attachProjection(Intent intent) {
        Intent data = intent.getParcelableExtra(EXTRA_PROJECTION_DATA);
        if (data == null) {
            return;
        }
        int resultCode = intent.getIntExtra(EXTRA_PROJECTION_RESULT, 0);
        int width = intent.getIntExtra(EXTRA_PROJECTION_WIDTH, 1);
        int height = intent.getIntExtra(EXTRA_PROJECTION_HEIGHT, 1);
        int dpi = intent.getIntExtra(EXTRA_PROJECTION_DPI, 160);
        MediaProjectionManager manager = (MediaProjectionManager) getSystemService(
                MEDIA_PROJECTION_SERVICE);
        if (manager == null) {
            return;
        }
        android.media.projection.MediaProjection projection = manager.getMediaProjection(resultCode, data);
        if (projection != null) {
            ScreenCaptureManager.attach(projection, width, height, dpi);
            updateReadiness();
            broadcastStatus();
        }
    }

    private JSONObject readiness() {
        GamAccessibilityService service = GamAccessibilityService.getInstance();
        if (service != null) {
            return service.readReadinessJson();
        }
        android.util.DisplayMetrics metrics = getResources().getDisplayMetrics();
        JSONObject result = new JSONObject();
        put(result, "accessibilityReady", false);
        put(result, "canScreenshot", ScreenCaptureManager.isActive());
        put(result, "displayWidth", metrics.widthPixels);
        put(result, "displayHeight", metrics.heightPixels);
        put(result, "displayDpi", metrics.densityDpi);
        put(result, "displayRotation", 0);
        return result;
    }

    private void updateReadiness() {
        if (!nodeRunning || !NativeNode.isLoaded()) {
            return;
        }
        NativeNode.nativeUpdateReadiness(readiness().toString());
        broadcastStatus();
    }

    private void stopNodeInternal() {
        if (stopping) {
            return;
        }
        stopping = true;
        GamAccessibilityService.setStatusListener(null);
        if (NativeNode.isLoaded()) {
            NativeNode.nativeStop();
        }
        ScreenCaptureManager.stop();
        LocalBridgeServer server = bridgeServer;
        bridgeServer = null;
        if (server != null) {
            server.close();
        }
        nodeRunning = false;
        stopForeground(true);
        broadcastStatus();
        stopSelf();
    }

    private void startForegroundFor(boolean projection) {
        createNotificationChannel();
        Notification notification = buildNotification("GAM 节点准备中");
        if (Build.VERSION.SDK_INT >= 29) {
            int type = ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC;
            if (projection) {
                type |= ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PROJECTION;
            }
            startForeground(NOTIFICATION_ID, notification, type);
        } else {
            startForeground(NOTIFICATION_ID, notification);
        }
    }

    private void updateNotification(String text) {
        NotificationManager manager = (NotificationManager) getSystemService(NOTIFICATION_SERVICE);
        if (manager != null) {
            manager.notify(NOTIFICATION_ID, buildNotification(text));
        }
    }

    private Notification buildNotification(String text) {
        Intent stopIntent = new Intent(this, GamNodeService.class).setAction(ACTION_STOP);
        PendingIntent stop = PendingIntent.getService(this, 1, stopIntent,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);
        return new Notification.Builder(this, CHANNEL_ID)
                .setSmallIcon(R.drawable.ic_notification)
                .setContentTitle(getString(R.string.app_name))
                .setContentText(text)
                .setOngoing(true)
                .setContentIntent(PendingIntent.getActivity(this, 2,
                        new Intent(this, MainActivity.class), PendingIntent.FLAG_IMMUTABLE))
                .addAction(new Notification.Action.Builder(null, "停止节点", stop).build())
                .build();
    }

    private void createNotificationChannel() {
        if (Build.VERSION.SDK_INT >= 26) {
            NotificationManager manager = (NotificationManager) getSystemService(NOTIFICATION_SERVICE);
            if (manager != null) {
                manager.createNotificationChannel(new NotificationChannel(CHANNEL_ID, "GAM 节点",
                        NotificationManager.IMPORTANCE_LOW));
            }
        }
    }

    private void broadcastStatus() {
        Intent status = new Intent(ACTION_BROADCAST_STATUS).setPackage(getPackageName());
        sendBroadcast(status);
    }

    private String randomToken() {
        byte[] bytes = new byte[32];
        random.nextBytes(bytes);
        StringBuilder result = new StringBuilder(64);
        for (byte value : bytes) {
            result.append(String.format("%02x", value & 0xff));
        }
        return result.toString();
    }

    private static void startServiceCompat(Context context, Intent intent) {
        if (Build.VERSION.SDK_INT >= 26) {
            context.startForegroundService(intent);
        } else {
            context.startService(intent);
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
