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
import android.graphics.Rect;
import android.view.accessibility.AccessibilityNodeInfo;
import android.view.accessibility.AccessibilityWindowInfo;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.lang.reflect.Field;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.concurrent.TimeUnit;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/** Reads the target display, lock/secure state, and accessibility windows. */
final class DeviceState {
    private static final int PRIMARY_DISPLAY_ID = 0;
    private static final long DUMPSYS_TIMEOUT_MS = 3000L;
    private static final int MAX_DUMPSYS_BYTES = 4 * 1024 * 1024;
    private static final long FLAG_SECURE = 0x2000L;
    private static final Pattern FLAG_PATTERN =
            Pattern.compile("(?:\\bflags?|\\bfl)\\s*[=:]\\s*(?:0x)?([0-9a-fA-F]+)",
                    Pattern.CASE_INSENSITIVE);
    private static final Pattern DISPLAY_ID_PATTERN = Pattern.compile(
            "(?:displayid|mdisplayid)\\s*[=:]\\s*(\\d+)", Pattern.CASE_INSENSITIVE);
    private static final Method WINDOW_DISPLAY_ID_METHOD =
            findMethod(AccessibilityWindowInfo.class, "getDisplayId");

    private final UiAutomation uiAutomation;
    private final boolean automationConnected;
    private final String automationDiagnostics;
    private final int uid;
    private final int targetDisplayId;
    private final VirtualDisplayHost virtualDisplayHost;

    DeviceState(UiAutomation uiAutomation, boolean automationConnected,
            String automationDiagnostics, int uid, int targetDisplayId,
            VirtualDisplayHost virtualDisplayHost) {
        this.uiAutomation = uiAutomation;
        this.automationConnected = automationConnected;
        this.automationDiagnostics = automationDiagnostics == null ? "" : automationDiagnostics;
        this.uid = uid;
        this.targetDisplayId = targetDisplayId;
        this.virtualDisplayHost = virtualDisplayHost;
    }

    DeviceState(UiAutomation uiAutomation, boolean automationConnected,
            String automationDiagnostics, int uid) {
        this(uiAutomation, automationConnected, automationDiagnostics, uid,
                PRIMARY_DISPLAY_ID, null);
    }

    int targetDisplayId() {
        return targetDisplayId;
    }

    static final class Display {
        final int id;
        final String name;
        final boolean primary;
        final int width;
        final int height;
        final int rotation;
        final int dpi;
        final double scaleFactor;

        Display(int id, String name, int width, int height, int rotation, int dpi) {
            this.id = id;
            this.name = name == null || name.length() == 0 ? "Built-in Screen" : name;
            this.primary = id == PRIMARY_DISPLAY_ID;
            this.width = Math.max(width, 0);
            this.height = Math.max(height, 0);
            this.rotation = rotation;
            this.dpi = Math.max(dpi, 0);
            this.scaleFactor = this.dpi / 160.0;
        }

        JSONObject toJson() {
            JSONObject json = new JSONObject();
            put(json, "id", Integer.toString(id));
            put(json, "name", name);
            put(json, "primary", primary);
            put(json, "width", width);
            put(json, "height", height);
            put(json, "rotation", rotation);
            put(json, "dpi", dpi);
            put(json, "scaleFactor", scaleFactor);
            return json;
        }
    }

    static final class WindowRecord {
        final int id;
        final String title;
        final String packageName;
        final int displayId;
        final int layer;
        final boolean active;
        final boolean focused;
        final int left;
        final int top;
        final int width;
        final int height;

        WindowRecord(int id, String title, String packageName, int displayId, int layer,
                boolean active, boolean focused, Rect bounds) {
            this.id = id;
            this.title = title == null ? "" : title;
            this.packageName = packageName == null ? "" : packageName;
            this.displayId = displayId;
            this.layer = layer;
            this.active = active;
            this.focused = focused;
            this.left = bounds == null ? 0 : bounds.left;
            this.top = bounds == null ? 0 : bounds.top;
            this.width = bounds == null ? 0 : Math.max(0, bounds.right - bounds.left);
            this.height = bounds == null ? 0 : Math.max(0, bounds.bottom - bounds.top);
        }

        JSONObject toJson() {
            JSONObject json = new JSONObject();
            put(json, "id", Integer.toString(id));
            put(json, "title", title);
            put(json, "packageName", packageName);
            put(json, "displayId", Integer.toString(displayId));
            put(json, "layer", layer);
            put(json, "active", active);
            put(json, "focused", focused);
            JSONObject bounds = new JSONObject();
            put(bounds, "x", left);
            put(bounds, "y", top);
            put(bounds, "width", width);
            put(bounds, "height", height);
            put(json, "bounds", bounds);
            return json;
        }
    }

    static final class Snapshot {
        final int uid;
        final boolean locked;
        final boolean secure;
        final String activePackage;
        final String activeActivity;
        final String view;
        final Display display;
        final List<WindowRecord> windows;
        final boolean automationConnected;
        final String diagnostics;

        Snapshot(int uid, boolean locked, boolean secure, String activePackage,
                String activeActivity, String view, Display display,
                List<WindowRecord> windows, boolean automationConnected, String diagnostics) {
            this.uid = uid;
            this.locked = locked;
            this.secure = secure;
            this.activePackage = activePackage == null ? "" : activePackage;
            this.activeActivity = activeActivity == null ? "" : activeActivity;
            this.view = view == null ? "" : view;
            this.display = display;
            this.windows = windows;
            this.automationConnected = automationConnected;
            this.diagnostics = diagnostics == null ? "" : diagnostics;
        }
    }

    Snapshot refresh() {
        StringBuilder diagnostics = new StringBuilder(automationDiagnostics);
        Display display = readDisplay(diagnostics);
        boolean locked = readLocked(diagnostics);
        SecureResult secureResult = readSecure(targetDisplayId, diagnostics);
        boolean secure = secureResult.secure || !secureResult.known;

        List<WindowRecord> windows = readWindows(diagnostics);
        String activePackage = "";
        int activeLayer = Integer.MIN_VALUE;
        String focusedPackage = "";
        int focusedLayer = Integer.MIN_VALUE;
        for (WindowRecord window : windows) {
            if (window.active && window.layer >= activeLayer) {
                activePackage = window.packageName;
                activeLayer = window.layer;
            }
            if (window.focused && window.layer >= focusedLayer) {
                focusedPackage = window.packageName;
                focusedLayer = window.layer;
            }
        }
        if (activePackage.length() == 0) {
            activePackage = focusedPackage;
        }

        String view = makeViewHash(locked, secure, display, activePackage, windows);
        return new Snapshot(uid, locked, secure, activePackage, "", view, display, windows,
                automationConnected, diagnostics.toString());
    }

    private Display readDisplay(StringBuilder diagnostics) {
        try {
            Class<?> globalClass = Class.forName("android.hardware.display.DisplayManagerGlobal");
            Method getInstance = findMethod(globalClass, "getInstance");
            Object global = getInstance.invoke(null);
            Method getDisplayInfo = findMethod(globalClass, "getDisplayInfo", int.class);
            Object info = getDisplayInfo.invoke(global, targetDisplayId);
            if (info == null) {
                throw new IllegalStateException("display info is unavailable");
            }
            int width = readInt(info, "logicalWidth", 0);
            int height = readInt(info, "logicalHeight", 0);
            int rawRotation = readInt(info, "rotation", 0);
            int dpi = readInt(info, "logicalDensityDpi", 0);
            String name = readString(info, "name", "Built-in Screen");
            if (targetDisplayId != PRIMARY_DISPLAY_ID && (width <= 0 || height <= 0)) {
                return virtualDisplayFallback();
            }
            return new Display(targetDisplayId, name, width, height,
                    rotationDegrees(rawRotation), dpi);
        } catch (Throwable e) {
            appendDiagnostic(diagnostics, "display: " + safeMessage(e));
            if (targetDisplayId != PRIMARY_DISPLAY_ID) {
                return virtualDisplayFallback();
            }
            return new Display(PRIMARY_DISPLAY_ID, "Built-in Screen", 0, 0, 0, 0);
        }
    }

    private Display virtualDisplayFallback() {
        if (virtualDisplayHost == null) {
            return new Display(targetDisplayId, "Virtual Display", 0, 0, 0, 0);
        }
        return new Display(targetDisplayId, "Virtual Display", virtualDisplayHost.width(),
                virtualDisplayHost.height(), 0, virtualDisplayHost.dpi());
    }

    private boolean readLocked(StringBuilder diagnostics) {
        try {
            Class<?> serviceManager = Class.forName("android.os.ServiceManager");
            Method getService = findMethod(serviceManager, "getService", String.class);
            Object binder = getService.invoke(null, "window");
            if (binder != null) {
                Class<?> stub = Class.forName("android.view.IWindowManager$Stub");
                Method asInterface = findMethod(stub, "asInterface", binder.getClass().getInterfaces());
                if (asInterface == null) {
                    for (Method method : stub.getDeclaredMethods()) {
                        if ("asInterface".equals(method.getName())
                                && method.getParameterTypes().length == 1) {
                            asInterface = accessible(method);
                            break;
                        }
                    }
                }
                if (asInterface != null) {
                    Object windowManager = asInterface.invoke(null, binder);
                    Method isKeyguardLocked = findMethod(windowManager.getClass(), "isKeyguardLocked");
                    if (isKeyguardLocked != null) {
                        Object value = isKeyguardLocked.invoke(windowManager);
                        if (value instanceof Boolean) {
                            return (Boolean) value;
                        }
                    }
                }
            }
        } catch (Throwable e) {
            appendDiagnostic(diagnostics, "keyguard reflection: " + safeMessage(e));
        }

        CommandResult policy = runCommand(new String[]{"dumpsys", "window", "policy"},
                DUMPSYS_TIMEOUT_MS, MAX_DUMPSYS_BYTES);
        if (policy == null || policy.timedOut || policy.exitCode != 0) {
            appendDiagnostic(diagnostics, "keyguard dumpsys unavailable");
            return false;
        }
        return parseKeyguard(policy.output);
    }

    private SecureResult readSecure(int displayId, StringBuilder diagnostics) {
        CommandResult windows = runCommand(new String[]{"dumpsys", "window", "windows"},
                DUMPSYS_TIMEOUT_MS, MAX_DUMPSYS_BYTES);
        if (windows == null || windows.timedOut || windows.exitCode != 0
                || windows.outputTruncated) {
            appendDiagnostic(diagnostics, "secure window dumpsys unavailable");
            return new SecureResult(false, false);
        }
        boolean foundWindow = false;
        for (String line : windows.output.split("\\r?\\n")) {
            if (isWindowHeader(line)) {
                foundWindow = true;
                break;
            }
        }
        if (!foundWindow) {
            appendDiagnostic(diagnostics, "secure window dumpsys format is unavailable");
            return new SecureResult(false, false);
        }
        return new SecureResult(true, parseSecureWindow(windows.output, displayId));
    }

    private List<WindowRecord> readWindows(StringBuilder diagnostics) {
        List<WindowRecord> result = new ArrayList<WindowRecord>();
        if (!automationConnected || uiAutomation == null) {
            return result;
        }
        List<AccessibilityWindowInfo> rawWindows = null;
        try {
            rawWindows = uiAutomation.getWindows();
            if (rawWindows == null) {
                return result;
            }
            for (AccessibilityWindowInfo window : rawWindows) {
                if (window == null) {
                    continue;
                }
                try {
                    int windowDisplayId = windowDisplayId(window);
                    if (targetDisplayId == PRIMARY_DISPLAY_ID && windowDisplayId < 0) {
                        windowDisplayId = PRIMARY_DISPLAY_ID;
                    }
                    if (targetDisplayId != PRIMARY_DISPLAY_ID
                            && windowDisplayId != targetDisplayId) {
                        continue;
                    }
                    Rect bounds = new Rect();
                    window.getBoundsInScreen(bounds);
                    String packageName = "";
                    AccessibilityNodeInfo root = null;
                    try {
                        root = window.getRoot();
                        if (root != null && root.getPackageName() != null) {
                            packageName = root.getPackageName().toString();
                        }
                    } finally {
                        recycle(root);
                    }
                    CharSequence title = window.getTitle();
                    result.add(new WindowRecord(window.getId(), toString(title), packageName,
                            windowDisplayId, window.getLayer(), window.isActive(),
                            window.isFocused(), bounds));
                } catch (Throwable e) {
                    appendDiagnostic(diagnostics, "window read: " + safeMessage(e));
                } finally {
                    recycle(window);
                }
            }
        } catch (Throwable e) {
            appendDiagnostic(diagnostics, "accessibility windows: " + safeMessage(e));
            if (rawWindows != null) {
                for (AccessibilityWindowInfo window : rawWindows) {
                    recycle(window);
                }
            }
        }
        return result;
    }

    private static String makeViewHash(boolean locked, boolean secure, Display display,
            String activePackage, List<WindowRecord> windows) {
        try {
            MessageDigest digest = MessageDigest.getInstance("SHA-256");
            StringBuilder canonical = new StringBuilder();
            canonical.append(locked).append('|').append(secure).append('|')
                    .append(display.width).append('|').append(display.height).append('|')
                    .append(display.rotation).append('|').append(activePackage).append('|');
            for (WindowRecord window : windows) {
                canonical.append(window.id).append('|').append(window.packageName).append('|')
                        .append(window.layer).append('|').append(window.active).append('|')
                        .append(window.focused).append('|').append(window.left).append('|')
                        .append(window.top).append('|').append(window.width).append('|')
                        .append(window.height).append(';');
            }
            byte[] hash = digest.digest(canonical.toString().getBytes(StandardCharsets.UTF_8));
            StringBuilder hex = new StringBuilder(hash.length * 2);
            for (byte value : hash) {
                hex.append(String.format(Locale.US, "%02x", value & 0xff));
            }
            return hex.toString();
        } catch (Exception e) {
            return "revision-" + locked + '-' + secure + '-' + display.width + '-'
                    + display.height + '-' + display.rotation + '-' + activePackage;
        }
    }

    private static boolean parseKeyguard(String output) {
        String[] lines = output.split("\\r?\\n");
        for (String line : lines) {
            String lower = line.toLowerCase(Locale.US);
            if (lower.contains("iskeyguardlocked=true")
                    || lower.contains("mshowinglockscreen=true")
                    || lower.contains("mdreaminglockscreen=true")) {
                return true;
            }
            boolean keyguardContext = lower.contains("keyguard")
                    || lower.contains("statusbarkeyguardviewmanager")
                    || lower.contains("windowmanagerservice");
            if (keyguardContext && lower.contains("showing=true")) {
                return true;
            }
        }
        return false;
    }

    private static boolean parseSecureWindow(String output, int displayId) {
        boolean inWindow = false;
        boolean visible = false;
        boolean secure = false;
        int currentDisplay = displayId;
        String[] lines = output.split("\\r?\\n");
        for (String line : lines) {
            if (isWindowHeader(line)) {
                if (inWindow && visible && secure && currentDisplay == displayId) {
                    return true;
                }
                inWindow = true;
                visible = false;
                secure = false;
                currentDisplay = displayId;
            }
            if (!inWindow) {
                continue;
            }
            Matcher displayMatcher = DISPLAY_ID_PATTERN.matcher(line);
            if (displayMatcher.find()) {
                try {
                    currentDisplay = Integer.parseInt(displayMatcher.group(1));
                } catch (NumberFormatException ignored) {
                    currentDisplay = displayId;
                }
            }
            String lower = line.toLowerCase(Locale.US);
            if (lower.contains("isonscreen=true") || lower.contains("isvisible=true")) {
                visible = true;
            }
            Matcher flagMatcher = FLAG_PATTERN.matcher(line);
            while (flagMatcher.find()) {
                try {
                    long flags = Long.parseLong(flagMatcher.group(1), 16);
                    secure = secure || (flags & FLAG_SECURE) != 0;
                } catch (NumberFormatException ignored) {
                    // A malformed flags line is not evidence of a secure window.
                }
            }
            if (lower.contains("flag_secure") && (lower.contains("flags") || lower.contains("mattrs"))) {
                secure = true;
            }
        }
        return inWindow && visible && secure && currentDisplay == displayId;
    }

    private static boolean isWindowHeader(String line) {
        String trimmed = line.trim();
        return trimmed.startsWith("Window #") && trimmed.contains("Window{");
    }

    static CommandResult runCommand(String[] argv, long timeoutMs, int maximumBytes) {
        Process process = null;
        Thread reader = null;
        final BoundedOutput output = new BoundedOutput(maximumBytes);
        try {
            process = new ProcessBuilder(argv).redirectErrorStream(true).start();
            final InputStream input = process.getInputStream();
            reader = new Thread(new Runnable() {
                @Override
                public void run() {
                    byte[] buffer = new byte[8192];
                    try {
                        int count;
                        while ((count = input.read(buffer)) >= 0) {
                            if (count > 0) {
                                output.write(buffer, 0, count);
                            }
                        }
                    } catch (IOException ignored) {
                        // The process may be destroyed when the timeout expires.
                    } finally {
                        try {
                            input.close();
                        } catch (IOException ignored) {
                            // Nothing to do.
                        }
                    }
                }
            }, "gam-command-reader");
            reader.setDaemon(true);
            reader.start();
            if (!process.waitFor(timeoutMs, TimeUnit.MILLISECONDS)) {
                process.destroyForcibly();
                return new CommandResult(-1, true, output.toStringUtf8(),
                        output.isTruncated());
            }
            if (reader != null) {
                reader.join(500L);
            }
            return new CommandResult(process.exitValue(), false, output.toStringUtf8(),
                    output.isTruncated());
        } catch (InterruptedException e) {
            if (process != null) {
                process.destroyForcibly();
            }
            Thread.currentThread().interrupt();
            return null;
        } catch (Throwable ignored) {
            if (process != null) {
                process.destroyForcibly();
            }
            return null;
        } finally {
            if (reader != null && reader.isAlive() && process != null) {
                process.destroy();
            }
        }
    }

    private static Method findMethod(Class<?> type, String name, Class<?>... parameterTypes) {
        try {
            return accessible(type.getMethod(name, parameterTypes));
        } catch (Throwable ignored) {
            try {
                return accessible(type.getDeclaredMethod(name, parameterTypes));
            } catch (Throwable ignoredAgain) {
                return null;
            }
        }
    }

    static int windowDisplayId(AccessibilityWindowInfo window) {
        if (WINDOW_DISPLAY_ID_METHOD == null) {
            return -1;
        }
        try {
            Object value = WINDOW_DISPLAY_ID_METHOD.invoke(window);
            return value instanceof Number ? ((Number) value).intValue() : -1;
        } catch (Throwable ignored) {
            return -1;
        }
    }

    private static Method accessible(Method method) {
        try {
            method.setAccessible(true);
        } catch (Throwable ignored) {
            // Public methods may still be invokable without changing access.
        }
        return method;
    }

    private static int readInt(Object object, String fieldName, int fallback) {
        Object value = readField(object, fieldName);
        return value instanceof Number ? ((Number) value).intValue() : fallback;
    }

    private static String readString(Object object, String fieldName, String fallback) {
        Object value = readField(object, fieldName);
        return value == null ? fallback : value.toString();
    }

    private static Object readField(Object object, String fieldName) {
        Class<?> type = object.getClass();
        while (type != null) {
            try {
                Field field = type.getDeclaredField(fieldName);
                try {
                    field.setAccessible(true);
                } catch (Throwable ignored) {
                    // The direct get below can still work for public fields.
                }
                return field.get(object);
            } catch (Throwable ignored) {
                type = type.getSuperclass();
            }
        }
        return null;
    }

    private static int rotationDegrees(int rotation) {
        switch (rotation) {
            case 1:
                return 90;
            case 2:
                return 180;
            case 3:
                return 270;
            default:
                return 0;
        }
    }

    private static void recycle(AccessibilityNodeInfo node) {
        if (node != null) {
            try {
                node.recycle();
            } catch (Throwable ignored) {
                // Binder objects can already be reclaimed by the framework.
            }
        }
    }

    private static void recycle(AccessibilityWindowInfo window) {
        if (window != null) {
            try {
                window.recycle();
            } catch (Throwable ignored) {
                // Binder objects can already be reclaimed by the framework.
            }
        }
    }

    private static String toString(CharSequence value) {
        return value == null ? "" : value.toString();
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

    private static void put(JSONObject object, String key, Object value) {
        try {
            object.put(key, value);
        } catch (JSONException e) {
            throw new IllegalStateException(e);
        }
    }

    private static final class SecureResult {
        final boolean known;
        final boolean secure;

        SecureResult(boolean known, boolean secure) {
            this.known = known;
            this.secure = secure;
        }
    }

    static final class CommandResult {
        final int exitCode;
        final boolean timedOut;
        final String output;
        final boolean outputTruncated;

        CommandResult(int exitCode, boolean timedOut, String output, boolean outputTruncated) {
            this.exitCode = exitCode;
            this.timedOut = timedOut;
            this.output = output;
            this.outputTruncated = outputTruncated;
        }
    }

    private static final class BoundedOutput {
        private final ByteArrayOutputStream output = new ByteArrayOutputStream();
        private final int maximum;
        private boolean truncated;

        BoundedOutput(int maximum) {
            this.maximum = maximum;
        }

        synchronized void write(byte[] bytes, int offset, int length) {
            if (length <= 0) {
                return;
            }
            int allowed = Math.min(length, Math.max(0, maximum - output.size()));
            if (allowed > 0) {
                output.write(bytes, offset, allowed);
            }
            if (allowed != length) {
                truncated = true;
            }
        }

        synchronized String toStringUtf8() {
            if (truncated) {
                return "";
            }
            return new String(output.toByteArray(), StandardCharsets.UTF_8);
        }

        synchronized boolean isTruncated() {
            return truncated;
        }
    }
}
