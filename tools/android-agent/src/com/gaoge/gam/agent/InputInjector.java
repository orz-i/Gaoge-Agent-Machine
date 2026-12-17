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
import android.os.Bundle;
import android.os.SystemClock;
import android.view.InputDevice;
import android.view.InputEvent;
import android.view.KeyCharacterMap;
import android.view.KeyEvent;
import android.view.MotionEvent;
import android.view.accessibility.AccessibilityNodeInfo;

import org.json.JSONObject;

import java.lang.reflect.Method;
import java.util.HashMap;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.atomic.AtomicLong;
import java.util.regex.Pattern;

/** Cancellable input, accessibility, and launcher operations. */
final class InputInjector {
    private static final int INJECT_INPUT_EVENT_MODE_WAIT_FOR_FINISH = 2;
    private static final long STOP_TIMEOUT_MS = 4000L;
    private static final Pattern PACKAGE_PATTERN = Pattern.compile(
            "^[A-Za-z][A-Za-z0-9_]*(\\.[A-Za-z][A-Za-z0-9_]*)+$");
    private static final Pattern COMPONENT_PATTERN = Pattern.compile("^[A-Za-z0-9_./$]+$");
    private static final Pattern SETTING_KEY_PATTERN =
            Pattern.compile("^[A-Za-z0-9_.-]{1,128}$");

    private final UiAutomation uiAutomation;
    private final boolean automationConnected;
    private final TreeInspector treeInspector;
    private final int uid;
    private final int targetDisplayId;
    private final Method setDisplayIdMethod;
    private final Object stateLock = new Object();
    private final AtomicLong cancellationEpoch = new AtomicLong(0L);

    private boolean pointerActive;
    private long pointerDownTime;
    private float pointerX;
    private float pointerY;
    private int activeKeyCode = -1;
    private long activeKeyDownTime;
    private Thread activeThread;

    InputInjector(UiAutomation uiAutomation, boolean automationConnected,
            TreeInspector treeInspector) {
        this(uiAutomation, automationConnected, treeInspector, 2000, 0);
    }

    InputInjector(UiAutomation uiAutomation, boolean automationConnected,
            TreeInspector treeInspector, int uid, int targetDisplayId) {
        this.uiAutomation = uiAutomation;
        this.automationConnected = automationConnected;
        this.treeInspector = treeInspector;
        this.uid = uid;
        this.targetDisplayId = targetDisplayId;
        this.setDisplayIdMethod = findDisplayIdMethod();
    }

    static final class Result {
        final boolean ok;
        final String method;
        final boolean delivered;
        final boolean cancelled;
        final boolean effectReadBack;
        final String errorCode;
        final String error;

        private Result(boolean ok, String method, boolean delivered, boolean cancelled,
                boolean effectReadBack, String errorCode, String error) {
            this.ok = ok;
            this.method = method;
            this.delivered = delivered;
            this.cancelled = cancelled;
            this.effectReadBack = effectReadBack;
            this.errorCode = errorCode;
            this.error = error;
        }

        static Result success(String method, boolean delivered, boolean effectReadBack) {
            return new Result(true, method, delivered, false, effectReadBack, null, null);
        }

        static Result failure(String method, String errorCode, boolean delivered,
                boolean cancelled, boolean effectReadBack, String error) {
            return new Result(false, method, delivered, cancelled, effectReadBack,
                    errorCode, error);
        }
    }

    static final class StopResult {
        final boolean idle;

        StopResult(boolean idle) {
            this.idle = idle;
        }
    }

    long currentEpoch() {
        return cancellationEpoch.get();
    }

    StopResult requestStop() {
        Thread threadToInterrupt;
        synchronized (stateLock) {
            cancellationEpoch.incrementAndGet();
            boolean releaseOk = true;
            if (pointerActive) {
                try {
                    releaseOk = releasePointerLocked(true);
                } catch (DisplayTargetingException e) {
                    releaseOk = false;
                }
            }
            if (activeKeyCode >= 0) {
                try {
                    releaseOk = releaseKeyLocked() && releaseOk;
                } catch (DisplayTargetingException e) {
                    releaseOk = false;
                }
            }
            threadToInterrupt = activeThread;
            stateLock.notifyAll();
            if (!releaseOk) {
                // Keep the active marker so the bounded wait below reports a timeout.
            }
        }
        if (threadToInterrupt != null && threadToInterrupt != Thread.currentThread()) {
            threadToInterrupt.interrupt();
        }

        long deadline = SystemClock.uptimeMillis() + STOP_TIMEOUT_MS;
        synchronized (stateLock) {
            while (pointerActive || activeKeyCode >= 0) {
                long remaining = deadline - SystemClock.uptimeMillis();
                if (remaining <= 0) {
                    return new StopResult(false);
                }
                try {
                    stateLock.wait(remaining);
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    return new StopResult(false);
                }
            }
            return new StopResult(true);
        }
    }

    Result execute(JSONObject request, long expectedEpoch) {
        ActionContext context = beginAction(expectedEpoch);
        try {
            if (context.isCancelled()) {
                return cancelledResult("input", false);
            }
            String kind = stringValue(request, "kind");
            if (kind == null || kind.length() == 0) {
                return Result.failure("none", "invalid_request", false, false, false,
                        "action kind is required");
            }
            if (targetDisplayId != 0 && requiresDisplayTargeting(kind, request)
                    && setDisplayIdMethod == null) {
                return Result.failure("input", "action_unsupported", false, false, false,
                        "display-targeted input is unavailable");
            }
            if ("tap".equals(kind)) {
                return tap(request, context);
            }
            if ("long_press".equals(kind)) {
                return longPress(request, context);
            }
            if ("swipe".equals(kind)) {
                return swipe(request, context);
            }
            if ("type".equals(kind)) {
                return type(request, context);
            }
            if ("key".equals(kind)) {
                return key(request, context);
            }
            if ("invoke".equals(kind)) {
                return invoke(request, context);
            }
            if ("set_value".equals(kind)) {
                return setValue(request, context);
            }
            if ("launch_app".equals(kind)) {
                return launchApp(request, context);
            }
            if ("stop_app".equals(kind)) {
                return stopApp(request, context);
            }
            if ("pm_clear".equals(kind)) {
                return clearPackage(request, context);
            }
            if ("settings_put".equals(kind)) {
                return putSetting(request, context);
            }
            if ("uinput_tap".equals(kind) || "uinput_swipe".equals(kind)) {
                return Result.failure("input", "action_unsupported", false, false, false,
                        "uinput requires a native uinput helper");
            }
            return Result.failure("none", "action_unsupported", false, false, false,
                    "unsupported action kind");
        } catch (Throwable e) {
            if (context.isCancelled()) {
                return cancelledResult("input", context.delivered);
            }
            if (e instanceof DisplayTargetingException) {
                return Result.failure("input", "action_unsupported", context.delivered, false,
                        false, "display-targeted input is unavailable");
            }
            return Result.failure("none", "action_failed", context.delivered, false, false,
                    safeMessage(e));
        } finally {
            endAction();
        }
    }

    private ActionContext beginAction(long expectedEpoch) {
        synchronized (stateLock) {
            activeThread = Thread.currentThread();
            return new ActionContext(expectedEpoch);
        }
    }

    private void endAction() {
        synchronized (stateLock) {
            activeThread = null;
            stateLock.notifyAll();
        }
    }

    private Result tap(JSONObject request, ActionContext context) {
        Float x = numberValue(request, "x");
        Float y = numberValue(request, "y");
        if (x == null || y == null) {
            return Result.failure("input", "invalid_request", false, false, false,
                    "tap coordinates are required");
        }
        if (!pointerDown(x, y, context)) {
            return context.isCancelled()
                    ? cancelledResult("input", false)
                    : injectionFailure(false);
        }
        context.delivered = true;
        if (!waitInterruptibly(context, 30L, 10L)) {
            releasePointer(true);
            return cancelledResult("input", true);
        }
        if (context.isCancelled()) {
            releasePointer(true);
            return cancelledResult("input", true);
        }
        if (!releasePointer(false)) {
            return injectionFailure(true);
        }
        return Result.success("input", true, false);
    }

    private Result longPress(JSONObject request, ActionContext context) {
        Float x = numberValue(request, "x");
        Float y = numberValue(request, "y");
        Integer duration = integerValue(request, "durationMs");
        if (x == null || y == null || duration == null || duration < 300 || duration > 5000) {
            return Result.failure("input", "invalid_request", false, false, false,
                    "long_press duration must be 300..5000ms");
        }
        if (!pointerDown(x, y, context)) {
            return context.isCancelled()
                    ? cancelledResult("input", false)
                    : injectionFailure(false);
        }
        context.delivered = true;
        if (!waitInterruptibly(context, duration, 20L)) {
            releasePointer(true);
            return cancelledResult("input", true);
        }
        if (context.isCancelled()) {
            releasePointer(true);
            return cancelledResult("input", true);
        }
        if (!releasePointer(false)) {
            return injectionFailure(true);
        }
        return Result.success("input", true, false);
    }

    private Result swipe(JSONObject request, ActionContext context) {
        Float startX = numberValue(request, "startX");
        Float startY = numberValue(request, "startY");
        Float endX = numberValue(request, "endX");
        Float endY = numberValue(request, "endY");
        Integer duration = integerValue(request, "durationMs");
        if (startX == null || startY == null || endX == null || endY == null
                || duration == null || duration < 50 || duration > 5000) {
            return Result.failure("input", "invalid_request", false, false, false,
                    "swipe duration must be 50..5000ms");
        }
        if (!pointerDown(startX, startY, context)) {
            return context.isCancelled()
                    ? cancelledResult("input", false)
                    : injectionFailure(false);
        }
        context.delivered = true;
        long start = SystemClock.uptimeMillis();
        while (true) {
            if (context.isCancelled()) {
                releasePointer(true);
                return cancelledResult("input", true);
            }
            long elapsed = SystemClock.uptimeMillis() - start;
            float fraction = Math.min(1.0f, elapsed / (float) duration);
            float x = startX + ((endX - startX) * fraction);
            float y = startY + ((endY - startY) * fraction);
            if (fraction >= 1.0f) {
                break;
            }
            if (!pointerMove(x, y, context)) {
                releasePointer(true);
                return context.isCancelled()
                        ? cancelledResult("input", true)
                        : injectionFailure(true);
            }
            if (!waitInterruptibly(context, 10L, 10L)) {
                releasePointer(true);
                return cancelledResult("input", true);
            }
        }
        if (context.isCancelled()) {
            releasePointer(true);
            return cancelledResult("input", true);
        }
        if (!pointerMove(endX, endY, context) || !releasePointer(false)) {
            return context.isCancelled()
                    ? cancelledResult("input", true)
                    : injectionFailure(true);
        }
        return Result.success("input", true, false);
    }

    private Result type(JSONObject request, ActionContext context) {
        String text = stringValue(request, "text");
        String channel = stringValue(request, "textChannel");
        if (text == null || channel == null) {
            return Result.failure("none", "invalid_request", false, false, false,
                    "text and textChannel are required");
        }
        if ("key_events_ascii".equals(channel)) {
            return typeWithKeyEvents(text, context);
        }
        if ("accessibility_set_text".equals(channel)) {
            return setFocusedText(text, context);
        }
        return Result.failure("none", "action_unsupported", false, false, false,
                "unsupported text channel");
    }

    private Result typeWithKeyEvents(String text, ActionContext context) {
        for (int index = 0; index < text.length(); index++) {
            char value = text.charAt(index);
            if (!((value >= 0x20 && value <= 0x7e) || value == '\n' || value == '\t')) {
                return Result.failure("input", "action_unsupported", false, false, false,
                        "key_events_ascii accepts printable ASCII, newline, and tab");
            }
        }
        if (context.isCancelled()) {
            return cancelledResult("input", false);
        }
        final KeyEvent[] events;
        try {
            events = KeyCharacterMap.load(KeyCharacterMap.VIRTUAL_KEYBOARD)
                    .getEvents(text.toCharArray());
        } catch (Throwable e) {
            return Result.failure("input", "action_failed", false, false, false,
                    "keyboard mapping unavailable");
        }
        if (events == null) {
            return Result.failure("input", "action_unsupported", false, false, false,
                    "keyboard mapping unavailable");
        }
        for (KeyEvent event : events) {
            if (context.isCancelled()) {
                return cancelledResult("input", context.delivered);
            }
            if (!injectKey(event, context)) {
                return context.isCancelled()
                        ? cancelledResult("input", context.delivered)
                        : injectionFailure(context.delivered);
            }
            if (context.isCancelled()) {
                return cancelledResult("input", context.delivered);
            }
        }
        return Result.success("input", context.delivered, false);
    }

    private Result setFocusedText(String text, ActionContext context) {
        if (!automationConnected || uiAutomation == null) {
            return Result.failure("accessibility", "automation_unavailable", false, false, false,
                    "UiAutomation is not connected");
        }
        AccessibilityNodeInfo node = null;
        try {
            node = uiAutomation.findFocus(AccessibilityNodeInfo.FOCUS_INPUT);
            if (node == null || !node.isEnabled() || !node.isEditable()) {
                return Result.failure("accessibility", "element_stale", false, false, false,
                        "focused input is unavailable");
            }
            if (context.isCancelled()) {
                return cancelledResult("accessibility", false);
            }
            Bundle arguments = new Bundle();
            arguments.putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE,
                    text);
            if (!node.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, arguments)) {
                return Result.failure("accessibility", "action_failed", false, false, false,
                        "focused input rejected text");
            }
            context.delivered = true;
            if (context.isCancelled()) {
                return cancelledResult("accessibility", true);
            }
            boolean effect = false;
            if (!node.isPassword() && node.refresh() && node.getText() != null) {
                effect = text.equals(node.getText().toString());
            }
            return Result.success("accessibility", true, effect);
        } catch (Throwable e) {
            if (context.isCancelled()) {
                return cancelledResult("accessibility", context.delivered);
            }
            return Result.failure("accessibility", "action_failed", context.delivered, false,
                    false, safeMessage(e));
        } finally {
            recycle(node);
        }
    }

    private Result key(JSONObject request, ActionContext context) {
        String name = stringValue(request, "key");
        Integer keyCode = keyCode(name);
        if (keyCode == null) {
            return Result.failure("input", "action_unsupported", false, false, false,
                    "unsupported key");
        }
        if (context.isCancelled()) {
            return cancelledResult("input", false);
        }
        long now = SystemClock.uptimeMillis();
        KeyEvent down = new KeyEvent(now, now, KeyEvent.ACTION_DOWN, keyCode, 0);
        down.setSource(InputDevice.SOURCE_KEYBOARD);
        if (!injectKey(down, context)) {
            return context.isCancelled()
                    ? cancelledResult("input", false)
                    : injectionFailure(false);
        }
        if (context.isCancelled()) {
            return cancelledResult("input", true);
        }
        KeyEvent up = new KeyEvent(now, SystemClock.uptimeMillis(), KeyEvent.ACTION_UP, keyCode, 0);
        up.setSource(InputDevice.SOURCE_KEYBOARD);
        if (!injectKey(up, context)) {
            return context.isCancelled()
                    ? cancelledResult("input", true)
                    : injectionFailure(true);
        }
        return Result.success("input", true, false);
    }

    private Result invoke(JSONObject request, ActionContext context) {
        if (!"accessibility".equals(stringValue(request, "mode"))) {
            return Result.failure("none", "action_unsupported", false, false, false,
                    "invoke requires accessibility mode");
        }
        String windowId = stringValue(request, "windowId");
        String refName = stringValue(request, "ref");
        if (windowId == null || refName == null) {
            return Result.failure("accessibility", "invalid_request", false, false, false,
                    "windowId and ref are required");
        }
        TreeInspector.NodeRef ref = treeInspector.findRef(windowId, refName);
        if (ref == null) {
            return Result.failure("accessibility", "element_stale", false, false, false,
                    "element reference is stale");
        }
        try {
            if (context.isCancelled() || !ref.node.refresh()) {
                return context.isCancelled()
                        ? cancelledResult("accessibility", false)
                        : Result.failure("accessibility", "element_stale", false, false, false,
                                "element reference is stale");
            }
            if (!ref.node.isEnabled()) {
                return Result.failure("accessibility", "action_failed", false, false, false,
                        "element is disabled");
            }
            if (!ref.node.performAction(AccessibilityNodeInfo.ACTION_CLICK)) {
                return Result.failure("accessibility", "action_failed", false, false, false,
                        "element rejected click");
            }
            context.delivered = true;
            if (context.isCancelled()) {
                return cancelledResult("accessibility", true);
            }
            return Result.success("accessibility", true, false);
        } catch (Throwable e) {
            if (context.isCancelled()) {
                return cancelledResult("accessibility", false);
            }
            return Result.failure("accessibility", "action_failed", false, false, false,
                    safeMessage(e));
        }
    }

    private Result setValue(JSONObject request, ActionContext context) {
        if (!"accessibility".equals(stringValue(request, "mode"))) {
            return Result.failure("none", "action_unsupported", false, false, false,
                    "set_value requires accessibility mode");
        }
        String windowId = stringValue(request, "windowId");
        String refName = stringValue(request, "ref");
        String text = stringValue(request, "text");
        if (windowId == null || refName == null || text == null) {
            return Result.failure("accessibility", "invalid_request", false, false, false,
                    "windowId, ref, and text are required");
        }
        TreeInspector.NodeRef ref = treeInspector.findRef(windowId, refName);
        if (ref == null) {
            return Result.failure("accessibility", "element_stale", false, false, false,
                    "element reference is stale");
        }
        try {
            if (context.isCancelled() || !ref.node.refresh()) {
                return context.isCancelled()
                        ? cancelledResult("accessibility", false)
                        : Result.failure("accessibility", "element_stale", false, false, false,
                                "element reference is stale");
            }
            if (!ref.node.isEnabled()) {
                return Result.failure("accessibility", "action_failed", false, false, false,
                        "element is disabled");
            }
            Bundle arguments = new Bundle();
            arguments.putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE,
                    text);
            if (!ref.node.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, arguments)) {
                return Result.failure("accessibility", "action_failed", false, false, false,
                        "element rejected text");
            }
            context.delivered = true;
            if (context.isCancelled()) {
                return cancelledResult("accessibility", true);
            }
            boolean effect = false;
            if (!ref.node.isPassword() && ref.node.refresh() && ref.node.getText() != null) {
                effect = text.equals(ref.node.getText().toString());
            }
            return Result.success("accessibility", true, effect);
        } catch (Throwable e) {
            if (context.isCancelled()) {
                return cancelledResult("accessibility", false);
            }
            return Result.failure("accessibility", "action_failed", false, false, false,
                    safeMessage(e));
        }
    }

    private Result launchApp(JSONObject request, ActionContext context) {
        String packageName = stringValue(request, "packageName");
        if (packageName == null || !PACKAGE_PATTERN.matcher(packageName).matches()) {
            return Result.failure("system", "invalid_request", false, false, false,
                    "invalid packageName");
        }
        DeviceState.CommandResult resolved = runCommand(new String[]{"cmd", "package", "resolve-activity",
                "--brief", "-c", "android.intent.category.LAUNCHER", packageName}, 5000L);
        if (context.isCancelled()) {
            return cancelledResult("system", false);
        }
        if (resolved == null || resolved.timedOut || resolved.exitCode != 0) {
            return Result.failure("system", "launch_failed", false, false, false,
                    "launcher activity could not be resolved");
        }
        String component = lastComponent(resolved.output, packageName);
        if (component == null) {
            return Result.failure("system", "launch_failed", false, false, false,
                    "launcher activity could not be resolved");
        }
        String[] startCommand = targetDisplayId == 0
                ? new String[]{"am", "start", "-W", "-n", component}
                : new String[]{"am", "start", "--display", Integer.toString(targetDisplayId),
                        "-W", "-n", component};
        DeviceState.CommandResult started = runCommand(startCommand, 10000L);
        if (context.isCancelled()) {
            return cancelledResult("system", false);
        }
        if (started == null || started.timedOut || started.exitCode != 0
                || started.output.contains("Error:")) {
            return Result.failure("system", "launch_failed", false, false, false,
                    "launcher activity failed to start");
        }
        return Result.success("system", true, true);
    }

    private Result stopApp(JSONObject request, ActionContext context) {
        if (uid != 0) {
            return permissionDenied();
        }
        String packageName = packageName(request);
        if (packageName == null) {
            return invalidPackage();
        }
        DeviceState.CommandResult result = runCommand(
                new String[]{"/system/bin/am", "force-stop", packageName},
                5000L);
        if (context.isCancelled()) {
            return cancelledResult("system", result != null);
        }
        if (result == null || result.timedOut || result.exitCode != 0) {
            return Result.failure("system", "action_failed", result != null, false, false,
                    "package force-stop failed");
        }
        return Result.success("system", true, false);
    }

    private Result clearPackage(JSONObject request, ActionContext context) {
        if (uid != 0) {
            return permissionDenied();
        }
        String packageName = packageName(request);
        if (packageName == null) {
            return invalidPackage();
        }
        DeviceState.CommandResult result = runCommand(
                new String[]{"/system/bin/pm", "clear", packageName},
                10000L);
        if (context.isCancelled()) {
            return cancelledResult("system", result != null);
        }
        boolean success = result != null && !result.timedOut && result.exitCode == 0
                && result.output.contains("Success");
        if (!success) {
            return Result.failure("system", "action_failed", result != null, false, false,
                    "package data clear failed");
        }
        return Result.success("system", true, true);
    }

    private Result putSetting(JSONObject request, ActionContext context) {
        if (uid != 0) {
            return permissionDenied();
        }
        String namespace = stringValue(request, "namespace");
        String settingKey = stringValue(request, "settingKey");
        Object rawValue = request.opt("settingValue");
        if (!("system".equals(namespace) || "secure".equals(namespace)
                || "global".equals(namespace))) {
            return Result.failure("system", "invalid_request", false, false, false,
                    "invalid settings namespace");
        }
        if (settingKey == null || !SETTING_KEY_PATTERN.matcher(settingKey).matches()) {
            return Result.failure("system", "invalid_request", false, false, false,
                    "invalid settingKey");
        }
        if (!request.has("settingValue") || !(rawValue instanceof String)) {
            return Result.failure("system", "invalid_request", false, false, false,
                    "settingValue must be a string");
        }
        String settingValue = (String) rawValue;
        if (settingValue.length() > 4096 || settingValue.indexOf('\0') >= 0) {
            return Result.failure("system", "invalid_request", false, false, false,
                    "invalid settingValue");
        }
        DeviceState.CommandResult putResult = runCommand(
                new String[]{"/system/bin/settings", "put", namespace, settingKey, settingValue},
                5000L);
        if (context.isCancelled()) {
            return cancelledResult("system", putResult != null);
        }
        if (putResult == null || putResult.timedOut || putResult.exitCode != 0) {
            return Result.failure("system", "action_failed", putResult != null, false, false,
                    "setting write failed");
        }
        DeviceState.CommandResult readResult = runCommand(
                new String[]{"/system/bin/settings", "get", namespace, settingKey}, 3000L);
        String readBack = readResult == null || readResult.timedOut || readResult.exitCode != 0
                || readResult.outputTruncated
                ? null : withoutLineTerminator(readResult.output);
        boolean effectReadBack = readBack != null && readBack.equals(settingValue);
        return Result.success("system", true, effectReadBack);
    }

    private static String withoutLineTerminator(String value) {
        if (value.endsWith("\r\n")) {
            return value.substring(0, value.length() - 2);
        }
        if (value.endsWith("\n") || value.endsWith("\r")) {
            return value.substring(0, value.length() - 1);
        }
        return value;
    }

    private static Result permissionDenied() {
        return Result.failure("system", "permission_denied", false, false, false,
                "action requires root");
    }

    private static Result invalidPackage() {
        return Result.failure("system", "invalid_request", false, false, false,
                "invalid packageName");
    }

    private static String packageName(JSONObject request) {
        String packageName = stringValue(request, "packageName");
        return packageName != null && PACKAGE_PATTERN.matcher(packageName).matches()
                ? packageName : null;
    }

    private boolean pointerDown(float x, float y, ActionContext context) {
        synchronized (stateLock) {
            if (context.isCancelled()) {
                return false;
            }
            long now = SystemClock.uptimeMillis();
            if (!sendMotionLocked(MotionEvent.ACTION_DOWN, x, y, now, now)) {
                return false;
            }
            pointerActive = true;
            pointerDownTime = now;
            pointerX = x;
            pointerY = y;
            return true;
        }
    }

    private boolean pointerMove(float x, float y, ActionContext context) {
        synchronized (stateLock) {
            if (context.isCancelled() || !pointerActive) {
                return false;
            }
            long now = SystemClock.uptimeMillis();
            if (!sendMotionLocked(MotionEvent.ACTION_MOVE, x, y, pointerDownTime, now)) {
                return false;
            }
            pointerX = x;
            pointerY = y;
            return true;
        }
    }

    private boolean releasePointer(boolean cancel) {
        synchronized (stateLock) {
            return releasePointerLocked(cancel);
        }
    }

    private boolean releasePointerLocked(boolean cancel) {
        if (!pointerActive) {
            return true;
        }
        long now = SystemClock.uptimeMillis();
        int action = cancel ? MotionEvent.ACTION_CANCEL : MotionEvent.ACTION_UP;
        if (!sendMotionLocked(action, pointerX, pointerY, pointerDownTime, now)) {
            return false;
        }
        pointerActive = false;
        stateLock.notifyAll();
        return true;
    }

    private boolean injectKey(KeyEvent event, ActionContext context) {
        synchronized (stateLock) {
            if (context.isCancelled()) {
                return false;
            }
            if (!injectRaw(event)) {
                return false;
            }
            if (event.getAction() == KeyEvent.ACTION_DOWN) {
                context.delivered = true;
                activeKeyCode = event.getKeyCode();
                activeKeyDownTime = event.getDownTime();
            } else if (event.getAction() == KeyEvent.ACTION_UP
                    && activeKeyCode == event.getKeyCode()) {
                activeKeyCode = -1;
                stateLock.notifyAll();
            }
            return true;
        }
    }

    private boolean releaseKeyLocked() {
        if (activeKeyCode < 0) {
            return true;
        }
        long now = SystemClock.uptimeMillis();
        KeyEvent up = new KeyEvent(activeKeyDownTime, now, KeyEvent.ACTION_UP, activeKeyCode, 0);
        up.setSource(InputDevice.SOURCE_KEYBOARD);
        if (!injectRaw(up)) {
            return false;
        }
        activeKeyCode = -1;
        stateLock.notifyAll();
        return true;
    }

    private boolean sendMotionLocked(int action, float x, float y, long downTime, long eventTime) {
        MotionEvent event = MotionEvent.obtain(downTime, eventTime, action, x, y, 0);
        event.setSource(InputDevice.SOURCE_TOUCHSCREEN);
        try {
            return injectRaw(event);
        } finally {
            event.recycle();
        }
    }

    private boolean injectRaw(InputEvent event) {
        if (targetDisplayId != 0 && !setDisplayId(event)) {
            throw new DisplayTargetingException();
        }
        if (automationConnected && uiAutomation != null) {
            try {
                if (uiAutomation.injectInputEvent(event, true)) {
                    return true;
                }
            } catch (Throwable ignored) {
                // Try the clean reflection fallback below.
            }
        }
        String[] classNames = new String[]{
                "android.hardware.input.InputManagerGlobal",
                "android.hardware.input.InputManager"
        };
        for (String className : classNames) {
            try {
                Class<?> type = Class.forName(className);
                Method getInstance = findMethod(type, "getInstance");
                if (getInstance == null) {
                    continue;
                }
                Object manager = getInstance.invoke(null);
                for (Method method : type.getDeclaredMethods()) {
                    if (!"injectInputEvent".equals(method.getName())
                            || method.getParameterTypes().length != 2) {
                        continue;
                    }
                    Class<?>[] parameters = method.getParameterTypes();
                    if (!parameters[0].isAssignableFrom(event.getClass())
                            && !parameters[0].isAssignableFrom(InputEvent.class)) {
                        continue;
                    }
                    try {
                        method.setAccessible(true);
                    } catch (Throwable ignored) {
                        // Public hidden methods can still be callable.
                    }
                    Object result = method.invoke(manager, event,
                            INJECT_INPUT_EVENT_MODE_WAIT_FOR_FINISH);
                    return result instanceof Boolean && (Boolean) result;
                }
            } catch (Throwable ignored) {
                // Try the next framework helper.
            }
        }
        return false;
    }

    private boolean setDisplayId(InputEvent event) {
        if (setDisplayIdMethod == null) {
            return false;
        }
        try {
            setDisplayIdMethod.invoke(event, targetDisplayId);
            return true;
        } catch (Throwable ignored) {
            return false;
        }
    }

    private static boolean requiresDisplayTargeting(String kind, JSONObject request) {
        if ("tap".equals(kind) || "long_press".equals(kind) || "swipe".equals(kind)
                || "key".equals(kind)) {
            return true;
        }
        return "type".equals(kind)
                && "key_events_ascii".equals(stringValue(request, "textChannel"));
    }

    private static Method findDisplayIdMethod() {
        try {
            Method method = InputEvent.class.getMethod("setDisplayId", int.class);
            try {
                method.setAccessible(true);
            } catch (Throwable ignored) {
                // Public method may still be invokable.
            }
            return method;
        } catch (Throwable ignored) {
            return null;
        }
    }

    private static Method findMethod(Class<?> type, String name) {
        try {
            Method method = type.getMethod(name);
            try {
                method.setAccessible(true);
            } catch (Throwable ignored) {
                // Public method.
            }
            return method;
        } catch (Throwable ignored) {
            try {
                Method method = type.getDeclaredMethod(name);
                try {
                    method.setAccessible(true);
                } catch (Throwable ignoredAgain) {
                    // Public method.
                }
                return method;
            } catch (Throwable ignoredAgain) {
                return null;
            }
        }
    }

    private static boolean waitInterruptibly(ActionContext context, long durationMs, long stepMs) {
        long deadline = SystemClock.uptimeMillis() + durationMs;
        while (true) {
            if (context.isCancelled()) {
                return false;
            }
            long remaining = deadline - SystemClock.uptimeMillis();
            if (remaining <= 0) {
                return true;
            }
            try {
                Thread.sleep(Math.min(stepMs, remaining));
            } catch (InterruptedException e) {
                return false;
            }
        }
    }

    private static Result injectionFailure(boolean delivered) {
        return Result.failure("input", "injection_failed", delivered, false, false,
                "input event was rejected");
    }

    private static Result cancelledResult(String method, boolean delivered) {
        return Result.failure(method, "cancelled", delivered, true, false, "action cancelled");
    }

    private static Float numberValue(JSONObject request, String key) {
        Object value = request.opt(key);
        if (!(value instanceof Number)) {
            return null;
        }
        float result = ((Number) value).floatValue();
        return Float.isNaN(result) || Float.isInfinite(result) ? null : result;
    }

    private static Integer integerValue(JSONObject request, String key) {
        Object value = request.opt(key);
        if (value instanceof Integer || value instanceof Short || value instanceof Byte) {
            return ((Number) value).intValue();
        }
        if (value instanceof Long) {
            long result = (Long) value;
            if (result >= Integer.MIN_VALUE && result <= Integer.MAX_VALUE) {
                return (int) result;
            }
        }
        return null;
    }

    private static String stringValue(JSONObject request, String key) {
        Object value = request.opt(key);
        return value instanceof String ? (String) value : null;
    }

    private static Integer keyCode(String value) {
        if (value == null) {
            return null;
        }
        Map<String, Integer> keys = new HashMap<String, Integer>();
        keys.put("back", KeyEvent.KEYCODE_BACK);
        keys.put("home", KeyEvent.KEYCODE_HOME);
        keys.put("recents", KeyEvent.KEYCODE_APP_SWITCH);
        keys.put("enter", KeyEvent.KEYCODE_ENTER);
        keys.put("delete", KeyEvent.KEYCODE_DEL);
        keys.put("tab", KeyEvent.KEYCODE_TAB);
        keys.put("escape", KeyEvent.KEYCODE_ESCAPE);
        keys.put("space", KeyEvent.KEYCODE_SPACE);
        keys.put("up", KeyEvent.KEYCODE_DPAD_UP);
        keys.put("down", KeyEvent.KEYCODE_DPAD_DOWN);
        keys.put("left", KeyEvent.KEYCODE_DPAD_LEFT);
        keys.put("right", KeyEvent.KEYCODE_DPAD_RIGHT);
        keys.put("volume_up", KeyEvent.KEYCODE_VOLUME_UP);
        keys.put("volume_down", KeyEvent.KEYCODE_VOLUME_DOWN);
        keys.put("wake", KeyEvent.KEYCODE_WAKEUP);
        return keys.get(value.toLowerCase(Locale.US));
    }

    private static String lastComponent(String output, String packageName) {
        String component = null;
        String[] lines = output == null ? new String[0] : output.split("\\r?\\n");
        for (String rawLine : lines) {
            String line = rawLine.trim();
            if (line.length() > 0 && line.contains("/")) {
                component = line;
            }
        }
        if (component == null || !component.startsWith(packageName + "/")
                || !COMPONENT_PATTERN.matcher(component).matches()) {
            return null;
        }
        return component;
    }

    private static DeviceState.CommandResult runCommand(String[] argv, long timeoutMs) {
        return DeviceState.runCommand(argv, timeoutMs, 1024 * 1024);
    }

    private static void recycle(AccessibilityNodeInfo node) {
        if (node != null) {
            try {
                node.recycle();
            } catch (Throwable ignored) {
                // The framework may have reclaimed this object already.
            }
        }
    }

    private static String safeMessage(Throwable throwable) {
        String message = throwable.getClass().getSimpleName();
        if (throwable.getMessage() != null && throwable.getMessage().length() > 0) {
            message += ": " + throwable.getMessage();
        }
        message = message.replace('\n', ' ').replace('\r', ' ');
        return message.length() > 256 ? message.substring(0, 256) : message;
    }

    private final class ActionContext {
        final long expectedEpoch;
        boolean delivered;

        ActionContext(long expectedEpoch) {
            this.expectedEpoch = expectedEpoch;
        }

        boolean isCancelled() {
            return cancellationEpoch.get() != expectedEpoch;
        }
    }

    private static final class DisplayTargetingException extends RuntimeException {
    }

}
