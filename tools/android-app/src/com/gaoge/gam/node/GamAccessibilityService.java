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

import android.accessibilityservice.AccessibilityService;
import android.accessibilityservice.AccessibilityService.ScreenshotResult;
import android.accessibilityservice.GestureDescription;
import android.app.KeyguardManager;
import android.graphics.Bitmap;
import android.graphics.ColorSpace;
import android.graphics.Path;
import android.graphics.Rect;
import android.hardware.HardwareBuffer;
import android.os.Build;
import android.os.Bundle;
import android.os.Process;
import android.view.Display;
import android.view.WindowManager;
import android.util.DisplayMetrics;
import android.view.accessibility.AccessibilityEvent;
import android.view.accessibility.AccessibilityNodeInfo;
import android.view.accessibility.AccessibilityWindowInfo;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;

/** L0 accessibility bridge for display state, tree inspection, and input. */
public final class GamAccessibilityService extends AccessibilityService {
    private static final AtomicReference<GamAccessibilityService> INSTANCE =
            new AtomicReference<>();
    private static final Map<String, CachedNode> NODE_CACHE = new HashMap<>();
    private static Runnable statusListener;
    private final AtomicReference<CountDownLatch> pendingGesture = new AtomicReference<>();

    public static GamAccessibilityService getInstance() {
        return INSTANCE.get();
    }

    public static boolean isConnected() {
        return INSTANCE.get() != null;
    }

    public static synchronized void setStatusListener(Runnable listener) {
        statusListener = listener;
    }

    @Override
    protected void onServiceConnected() {
        super.onServiceConnected();
        INSTANCE.set(this);
        notifyStatus();
    }

    @Override
    public boolean onUnbind(android.content.Intent intent) {
        INSTANCE.compareAndSet(this, null);
        clearNodeCache();
        notifyStatus();
        return super.onUnbind(intent);
    }

    @Override
    public void onDestroy() {
        INSTANCE.compareAndSet(this, null);
        clearNodeCache();
        notifyStatus();
        super.onDestroy();
    }

    @Override
    public void onAccessibilityEvent(AccessibilityEvent event) {
    }

    @Override
    public void onInterrupt() {
    }

    public JSONObject readDisplayJson() {
        DisplayMetrics metrics = new DisplayMetrics();
        WindowManager manager = (WindowManager) getSystemService(WINDOW_SERVICE);
        int width = 0;
        int height = 0;
        if (manager != null) {
            if (Build.VERSION.SDK_INT >= 30) {
                Rect bounds = manager.getCurrentWindowMetrics().getBounds();
                width = bounds.width();
                height = bounds.height();
            } else {
                manager.getDefaultDisplay().getRealMetrics(metrics);
                width = metrics.widthPixels;
                height = metrics.heightPixels;
            }
            manager.getDefaultDisplay().getMetrics(metrics);
        }
        if (width <= 0 || height <= 0) {
            metrics = getResources().getDisplayMetrics();
            width = metrics.widthPixels;
            height = metrics.heightPixels;
        }
        int rotation = manager == null ? 0 : manager.getDefaultDisplay().getRotation();
        JSONObject display = new JSONObject();
        put(display, "id", "0");
        put(display, "name", "Built-in Screen");
        put(display, "primary", true);
        put(display, "width", width);
        put(display, "height", height);
        put(display, "rotation", rotationDegrees(rotation));
        put(display, "dpi", metrics.densityDpi);
        put(display, "scaleFactor", metrics.density);
        return display;
    }

    public JSONObject readReadinessJson() {
        JSONObject display = readDisplayJson();
        JSONObject readiness = new JSONObject();
        put(readiness, "accessibilityReady", true);
        put(readiness, "canScreenshot", Build.VERSION.SDK_INT >= 30
                || ScreenCaptureManager.isActive());
        put(readiness, "displayWidth", display.optInt("width", 0));
        put(readiness, "displayHeight", display.optInt("height", 0));
        put(readiness, "displayDpi", display.optInt("dpi", 0));
        put(readiness, "displayRotation", display.optInt("rotation", 0));
        return readiness;
    }

    public JSONObject buildStateJson(boolean includeTree, JSONObject query) {
        JSONObject display = readDisplayJson();
        JSONArray windows = new JSONArray();
        String activePackage = "";
        for (AccessibilityWindowInfo window : getWindows()) {
            if (Build.VERSION.SDK_INT >= 30 && window.getDisplayId() != Display.DEFAULT_DISPLAY) {
                continue;
            }
            Rect bounds = new Rect();
            window.getBoundsInScreen(bounds);
            AccessibilityNodeInfo root = window.getRoot();
            String packageName = "";
            if (root != null) {
                try {
                    packageName = string(root.getPackageName());
                } finally {
                    root.recycle();
                }
            }
            JSONObject item = new JSONObject();
            put(item, "id", Integer.toString(window.getId()));
            put(item, "title", string(window.getTitle()));
            put(item, "packageName", packageName);
            put(item, "activityName", "");
            put(item, "displayId", "0");
            put(item, "layer", window.getLayer());
            put(item, "active", window.isActive());
            put(item, "focused", window.isFocused());
            put(item, "bounds", bounds(bounds));
            windows.put(item);
            if ((window.isActive() || window.isFocused()) && activePackage.length() == 0) {
                activePackage = packageName;
            }
        }
        JSONObject state = new JSONObject();
        boolean locked = isLocked();
        put(state, "uid", Process.myUid());
        put(state, "locked", locked);
        put(state, "secure", false);
        put(state, "activePackage", activePackage);
        put(state, "display", display);
        put(state, "windows", windows);
        put(state, "view", viewToken(display, locked, windows));
        put(state, "elements", new JSONArray());
        put(state, "elementsTruncated", false);
        if (includeTree && !locked) {
            fillTree(state, query);
        } else {
            clearNodeCache();
        }
        return state;
    }

    public ScreenCaptureManager.CaptureOutcome captureScreenshot(int maxBytes) {
        if (ScreenCaptureManager.isActive()) {
            return ScreenCaptureManager.capturePng(maxBytes);
        }
        if (Build.VERSION.SDK_INT < 30) {
            return new ScreenCaptureManager.CaptureOutcome(null, 0, 0,
                    "capability_unavailable", "MediaProjection consent required on Android 10");
        }
        final CountDownLatch latch = new CountDownLatch(1);
        final AtomicReference<ScreenCaptureManager.CaptureOutcome> result = new AtomicReference<>();
        takeScreenshot(Display.DEFAULT_DISPLAY, getMainExecutor(), new TakeScreenshotCallback() {
            @Override
            public void onSuccess(ScreenshotResult screenshot) {
                HardwareBuffer hardwareBuffer = null;
                Bitmap hardwareBitmap = null;
                Bitmap bitmap = null;
                try {
                    hardwareBuffer = screenshot.getHardwareBuffer();
                    ColorSpace colorSpace = screenshot.getColorSpace();
                    hardwareBitmap = Bitmap.wrapHardwareBuffer(hardwareBuffer, colorSpace);
                    if (hardwareBitmap == null) {
                        result.set(new ScreenCaptureManager.CaptureOutcome(null, 0, 0,
                                "capture_failed", "screenshot bitmap unavailable"));
                    } else {
                        bitmap = hardwareBitmap.copy(Bitmap.Config.ARGB_8888, false);
                        ByteArrayOutputStream output = new ByteArrayOutputStream();
                        boolean compressed = bitmap.compress(Bitmap.CompressFormat.PNG, 100,
                                new LimitedOutputStream(output, maxBytes));
                        if (!compressed || output.size() > maxBytes) {
                            result.set(new ScreenCaptureManager.CaptureOutcome(null, 0, 0,
                                    "capture_too_large", "PNG exceeds the payload limit"));
                        } else {
                            result.set(new ScreenCaptureManager.CaptureOutcome(output.toByteArray(),
                                    bitmap.getWidth(), bitmap.getHeight(), null, null));
                        }
                    }
                } catch (ScreenCaptureManager.OutputLimitException exception) {
                    result.set(new ScreenCaptureManager.CaptureOutcome(null, 0, 0,
                            "capture_too_large", "PNG exceeds the payload limit"));
                } catch (RuntimeException exception) {
                    result.set(new ScreenCaptureManager.CaptureOutcome(null, 0, 0,
                            "capture_failed", exception.getMessage() == null
                                    ? "screenshot failed" : exception.getMessage()));
                } finally {
                    if (bitmap != null) {
                        bitmap.recycle();
                    }
                    if (hardwareBitmap != null) {
                        hardwareBitmap.recycle();
                    }
                    if (hardwareBuffer != null) {
                        hardwareBuffer.close();
                    }
                    latch.countDown();
                }
            }

            @Override
            public void onFailure(int errorCode) {
                String code = errorCode == ERROR_TAKE_SCREENSHOT_SECURE_WINDOW
                        ? "secure_window_blocked" : "capture_failed";
                result.set(new ScreenCaptureManager.CaptureOutcome(null, 0, 0, code,
                        errorCode == ERROR_TAKE_SCREENSHOT_SECURE_WINDOW
                                ? "secure window blocked screenshot" : "takeScreenshot error " + errorCode));
                latch.countDown();
            }
        });
        try {
            if (!latch.await(5, TimeUnit.SECONDS)) {
                return new ScreenCaptureManager.CaptureOutcome(null, 0, 0,
                        "capture_timeout", "screenshot timed out");
            }
        } catch (InterruptedException exception) {
            Thread.currentThread().interrupt();
            return new ScreenCaptureManager.CaptureOutcome(null, 0, 0,
                    "capture_cancelled", "screenshot interrupted");
        }
        return result.get() == null ? new ScreenCaptureManager.CaptureOutcome(null, 0, 0,
                "capture_failed", "screenshot returned no result") : result.get();
    }

    public JSONObject executeAction(JSONObject request) {
        String kind = request.optString("kind", "");
        ActionResult result;
        if ("tap".equals(kind) || "long_press".equals(kind) || "swipe".equals(kind)) {
            result = gesture(kind, request);
        } else if ("key".equals(kind)) {
            result = key(request.optString("key", ""));
        } else if ("type".equals(kind)) {
            result = typeText(request);
        } else if ("invoke".equals(kind) || "set_value".equals(kind)) {
            result = cachedAction(kind, request);
        } else if ("launch_app".equals(kind)) {
            result = launchApp(request.optString("packageName", ""));
        } else {
            result = ActionResult.failure("none", "action_unsupported", false,
                    "requires privileged tier");
        }
        JSONObject response = new JSONObject();
        JSONObject state = buildStateJson(false, null);
        put(response, "ok", result.ok);
        put(response, "method", result.method);
        put(response, "delivered", result.delivered);
        put(response, "effectReadBack", result.effectReadBack);
        put(response, "activePackage", state.optString("activePackage", ""));
        put(response, "displayId", "0");
        put(response, "width", state.optJSONObject("display").optInt("width", 0));
        put(response, "height", state.optJSONObject("display").optInt("height", 0));
        put(response, "rotation", state.optJSONObject("display").optInt("rotation", 0));
        put(response, "locked", state.optBoolean("locked", false));
        put(response, "secure", false);
        put(response, "view", state.optString("view", ""));
        if (result.errorCode != null) {
            put(response, "errorCode", result.errorCode);
        }
        if (result.error != null) {
            put(response, "error", result.error);
        }
        return response;
    }

    public void stopActive() {
        CountDownLatch latch = pendingGesture.getAndSet(null);
        if (latch != null) {
            latch.countDown();
        }
    }

    public synchronized void clearNodeCache() {
        for (CachedNode cached : NODE_CACHE.values()) {
            cached.node.recycle();
        }
        NODE_CACHE.clear();
    }

    private ActionResult gesture(String kind, JSONObject request) {
        Path path = new Path();
        long duration;
        if ("swipe".equals(kind)) {
            path.moveTo((float) request.optDouble("startX", 0), (float) request.optDouble("startY", 0));
            path.lineTo((float) request.optDouble("endX", 0), (float) request.optDouble("endY", 0));
            duration = clamp(request.optInt("durationMs", 300), 50, 5000);
        } else {
            float x = (float) request.optDouble("x", 0);
            float y = (float) request.optDouble("y", 0);
            path.moveTo(x, y);
            duration = "long_press".equals(kind)
                    ? clamp(request.optInt("durationMs", 600), 300, 5000) : 50;
        }
        CountDownLatch latch = new CountDownLatch(1);
        pendingGesture.set(latch);
        boolean dispatched = dispatchGesture(new GestureDescription.Builder()
                .addStroke(new GestureDescription.StrokeDescription(path, 0, duration)).build(),
                new GestureResultCallback() {
                    @Override
                    public void onCompleted(GestureDescription gestureDescription) {
                        latch.countDown();
                    }

                    @Override
                    public void onCancelled(GestureDescription gestureDescription) {
                        latch.countDown();
                    }
                }, null);
        if (!dispatched) {
            pendingGesture.compareAndSet(latch, null);
            return ActionResult.failure("accessibility_gesture", "action_failed", false,
                    "gesture was not dispatched");
        }
        try {
            boolean completed = latch.await(duration + 2000, TimeUnit.MILLISECONDS);
            pendingGesture.compareAndSet(latch, null);
            return completed ? ActionResult.success("accessibility_gesture")
                    : ActionResult.failure("accessibility_gesture", "action_timeout", true,
                            "gesture did not complete");
        } catch (InterruptedException exception) {
            Thread.currentThread().interrupt();
            return ActionResult.failure("accessibility_gesture", "action_cancelled", true,
                    "gesture interrupted");
        }
    }

    private ActionResult key(String key) {
        int action;
        if ("back".equals(key)) {
            action = GLOBAL_ACTION_BACK;
        } else if ("home".equals(key)) {
            action = GLOBAL_ACTION_HOME;
        } else if ("recents".equals(key)) {
            action = GLOBAL_ACTION_RECENTS;
        } else {
            return ActionResult.failure("none", "action_unsupported", false, "unsupported key");
        }
        return performGlobalAction(action)
                ? ActionResult.success("accessibility_global_action")
                : ActionResult.failure("accessibility_global_action", "action_failed", false,
                        "global action was not delivered");
    }

    private ActionResult typeText(JSONObject request) {
        if (!"accessibility_set_text".equals(request.optString("textChannel", ""))) {
            return ActionResult.failure("none", "action_unsupported", false,
                    "text channel is unsupported");
        }
        AccessibilityNodeInfo node = findFocus(AccessibilityNodeInfo.FOCUS_INPUT);
        if (node == null) {
            return ActionResult.failure("accessibility_set_text", "element_stale", false,
                    "focused editable element is unavailable");
        }
        try {
            Bundle arguments = new Bundle();
            arguments.putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE,
                    request.optString("text", ""));
            return node.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, arguments)
                    ? ActionResult.success("accessibility_set_text")
                    : ActionResult.failure("accessibility_set_text", "action_failed", false,
                            "text was not accepted");
        } finally {
            node.recycle();
        }
    }

    private synchronized ActionResult cachedAction(String kind, JSONObject request) {
        CachedNode cached = NODE_CACHE.get(request.optString("ref", ""));
        if (cached == null || !cached.windowId.equals(request.optString("windowId", ""))) {
            return ActionResult.failure("accessibility_node", "element_stale", false,
                    "element reference is stale");
        }
        Bundle arguments = null;
        int action = AccessibilityNodeInfo.ACTION_CLICK;
        if ("set_value".equals(kind)) {
            action = AccessibilityNodeInfo.ACTION_SET_TEXT;
            arguments = new Bundle();
            arguments.putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE,
                    request.optString("text", ""));
        }
        return cached.node.performAction(action, arguments)
                ? ActionResult.success("accessibility_node")
                : ActionResult.failure("accessibility_node", "action_failed", false,
                        "element action was not accepted");
    }

    private ActionResult launchApp(String packageName) {
        android.content.Intent intent = getPackageManager().getLaunchIntentForPackage(packageName);
        if (intent == null) {
            return ActionResult.failure("package_manager", "action_failed", false,
                    "launch intent is unavailable");
        }
        intent.addFlags(android.content.Intent.FLAG_ACTIVITY_NEW_TASK);
        try {
            startActivity(intent);
            return ActionResult.success("package_manager");
        } catch (RuntimeException exception) {
            return ActionResult.failure("package_manager", "action_failed", false,
                    "application could not be launched");
        }
    }

    private void fillTree(JSONObject state, JSONObject query) {
        String windowId = query == null ? "" : query.optString("windowId", "");
        if (windowId.length() == 0) {
            return;
        }
        AccessibilityNodeInfo root = null;
        for (AccessibilityWindowInfo window : getWindows()) {
            if (Integer.toString(window.getId()).equals(windowId)) {
                root = window.getRoot();
                break;
            }
        }
        if (root == null) {
            put(state, "treeErrorCode", "window_not_found");
            return;
        }
        clearNodeCache();
        JSONArray elements = new JSONArray();
        int maxDepth = query.optInt("maxDepth", 12);
        int maxElements = query.optInt("maxElements", 300);
        TreeCounter counter = new TreeCounter(Math.max(0, maxDepth), Math.max(1, maxElements));
        try {
            visit(root, "", windowId, 0, elements, counter);
        } finally {
            root.recycle();
        }
        put(state, "elements", elements);
        put(state, "elementsTruncated", counter.truncated);
    }

    private void visit(AccessibilityNodeInfo node, String parentRef, String windowId, int depth,
            JSONArray elements, TreeCounter counter) {
        if (counter.truncated) {
            return;
        }
        String ref = windowId + ":" + counter.nextRef++;
        Rect nodeBounds = new Rect();
        node.getBoundsInScreen(nodeBounds);
        boolean password = node.isPassword();
        JSONObject element = new JSONObject();
        put(element, "ref", ref);
        put(element, "parentRef", parentRef);
        put(element, "windowId", windowId);
        put(element, "role", role(node));
        put(element, "platformRole", string(node.getClassName()));
        put(element, "name", password ? "" : string(node.getText()));
        put(element, "automationId", string(node.getViewIdResourceName()));
        put(element, "value", password ? "" : string(node.getText()));
        put(element, "contentDesc", password ? "" : string(node.getContentDescription()));
        put(element, "enabled", node.isEnabled());
        put(element, "focused", node.isFocused());
        put(element, "selected", node.isSelected());
        put(element, "checked", node.isChecked());
        put(element, "offscreen", !node.isVisibleToUser());
        put(element, "readOnly", !node.isEditable());
        put(element, "password", password);
        put(element, "actions", actions(node));
        put(element, "bounds", bounds(nodeBounds));
        put(element, "depth", depth);
        elements.put(element);
        synchronized (this) {
            NODE_CACHE.put(ref, new CachedNode(AccessibilityNodeInfo.obtain(node), windowId));
        }
        if (elements.length() >= counter.maxElements) {
            counter.truncated = node.getChildCount() > 0;
            return;
        }
        if (depth >= counter.maxDepth) {
            return;
        }
        for (int index = 0; index < node.getChildCount(); index++) {
            AccessibilityNodeInfo child = node.getChild(index);
            if (child != null) {
                try {
                    visit(child, ref, windowId, depth + 1, elements, counter);
                } finally {
                    child.recycle();
                }
            }
            if (counter.truncated) {
                return;
            }
        }
    }

    private static JSONArray actions(AccessibilityNodeInfo node) {
        JSONArray result = new JSONArray();
        int actions = node.getActions();
        addAction(result, actions, AccessibilityNodeInfo.ACTION_CLICK, "invoke");
        addAction(result, actions, AccessibilityNodeInfo.ACTION_SET_TEXT, "set_value");
        addAction(result, actions, AccessibilityNodeInfo.ACTION_SCROLL_FORWARD, "scroll_forward");
        addAction(result, actions, AccessibilityNodeInfo.ACTION_SCROLL_BACKWARD, "scroll_backward");
        return result;
    }

    private static void addAction(JSONArray output, int actions, int action, String name) {
        if ((actions & action) != 0) {
            output.put(name);
        }
    }

    private static String role(AccessibilityNodeInfo node) {
        String className = string(node.getClassName());
        int separator = className.lastIndexOf('.');
        return separator >= 0 ? className.substring(separator + 1).toLowerCase() : className.toLowerCase();
    }

    private static JSONObject bounds(Rect rect) {
        JSONObject result = new JSONObject();
        put(result, "x", rect.left);
        put(result, "y", rect.top);
        put(result, "width", rect.right - rect.left);
        put(result, "height", rect.bottom - rect.top);
        return result;
    }

    private static String viewToken(JSONObject display, boolean locked, JSONArray windows) {
        return sha256(display.toString() + locked + windows.toString());
    }

    private static String sha256(String value) {
        try {
            return hex(MessageDigest.getInstance("SHA-256").digest(
                    value.getBytes(StandardCharsets.UTF_8)));
        } catch (NoSuchAlgorithmException exception) {
            throw new IllegalStateException(exception);
        }
    }

    private static String hex(byte[] bytes) {
        StringBuilder result = new StringBuilder(bytes.length * 2);
        for (byte value : bytes) {
            result.append(String.format("%02x", value & 0xff));
        }
        return result.toString();
    }

    private boolean isLocked() {
        KeyguardManager manager = (KeyguardManager) getSystemService(KEYGUARD_SERVICE);
        return manager != null && manager.isKeyguardLocked();
    }

    private static String string(CharSequence value) {
        return value == null ? "" : value.toString();
    }

    private static int rotationDegrees(int rotation) {
        return rotation == SurfaceRotation.ROTATION_90 ? 90
                : rotation == SurfaceRotation.ROTATION_180 ? 180
                : rotation == SurfaceRotation.ROTATION_270 ? 270 : 0;
    }

    private static int clamp(int value, int minimum, int maximum) {
        return Math.max(minimum, Math.min(maximum, value));
    }

    private static void notifyStatus() {
        Runnable listener;
        synchronized (GamAccessibilityService.class) {
            listener = statusListener;
        }
        if (listener != null) {
            listener.run();
        }
    }

    private static void put(JSONObject object, String key, Object value) {
        try {
            object.put(key, value);
        } catch (JSONException exception) {
            throw new IllegalStateException(exception);
        }
    }

    private static final class SurfaceRotation {
        static final int ROTATION_90 = 1;
        static final int ROTATION_180 = 2;
        static final int ROTATION_270 = 3;

        private SurfaceRotation() {
        }
    }

    private static final class CachedNode {
        final AccessibilityNodeInfo node;
        final String windowId;

        CachedNode(AccessibilityNodeInfo node, String windowId) {
            this.node = node;
            this.windowId = windowId;
        }
    }

    private static final class TreeCounter {
        final int maxDepth;
        final int maxElements;
        int nextRef;
        boolean truncated;

        TreeCounter(int maxDepth, int maxElements) {
            this.maxDepth = maxDepth;
            this.maxElements = maxElements;
        }
    }

    private static final class ActionResult {
        final boolean ok;
        final String method;
        final boolean delivered;
        final boolean effectReadBack;
        final String errorCode;
        final String error;

        private ActionResult(boolean ok, String method, boolean delivered, boolean effectReadBack,
                String errorCode, String error) {
            this.ok = ok;
            this.method = method;
            this.delivered = delivered;
            this.effectReadBack = effectReadBack;
            this.errorCode = errorCode;
            this.error = error;
        }

        static ActionResult success(String method) {
            return new ActionResult(true, method, true, false, null, null);
        }

        static ActionResult failure(String method, String code, boolean delivered, String error) {
            return new ActionResult(false, method, delivered, false, code, error);
        }
    }

    private static final class LimitedOutputStream extends java.io.OutputStream {
        private final ByteArrayOutputStream output;
        private final int limit;

        LimitedOutputStream(ByteArrayOutputStream output, int limit) {
            this.output = output;
            this.limit = limit;
        }

        @Override
        public void write(int value) {
            if (output.size() >= limit) {
                throw new ScreenCaptureManager.OutputLimitException();
            }
            output.write(value);
        }

        @Override
        public void write(byte[] bytes, int offset, int length) {
            if (length > limit - output.size()) {
                throw new ScreenCaptureManager.OutputLimitException();
            }
            output.write(bytes, offset, length);
        }
    }
}
