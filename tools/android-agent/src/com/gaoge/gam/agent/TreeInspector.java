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

import android.graphics.Rect;
import android.view.accessibility.AccessibilityNodeInfo;
import android.view.accessibility.AccessibilityWindowInfo;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import android.app.UiAutomation;

import java.util.ArrayDeque;
import java.util.HashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;

/** Traverses accessibility trees and owns the short-lived node reference cache. */
final class TreeInspector {
    private final UiAutomation uiAutomation;
    private final boolean automationConnected;
    private final int targetDisplayId;
    private final Map<String, NodeRef> refs = new HashMap<String, NodeRef>();

    TreeInspector(UiAutomation uiAutomation, boolean automationConnected) {
        this(uiAutomation, automationConnected, 0);
    }

    TreeInspector(UiAutomation uiAutomation, boolean automationConnected, int targetDisplayId) {
        this.uiAutomation = uiAutomation;
        this.automationConnected = automationConnected;
        this.targetDisplayId = targetDisplayId;
    }

    static final class NodeRef {
        final String windowId;
        final AccessibilityNodeInfo node;

        NodeRef(String windowId, AccessibilityNodeInfo node) {
            this.windowId = windowId;
            this.node = node;
        }
    }

    static final class SnapshotResult {
        final boolean ok;
        final String errorCode;
        final String error;
        final JSONArray elements;
        final boolean elementsTruncated;

        private SnapshotResult(boolean ok, String errorCode, String error,
                JSONArray elements, boolean elementsTruncated) {
            this.ok = ok;
            this.errorCode = errorCode;
            this.error = error;
            this.elements = elements;
            this.elementsTruncated = elementsTruncated;
        }

        static SnapshotResult success(JSONArray elements, boolean truncated) {
            return new SnapshotResult(true, null, null, elements, truncated);
        }

        static SnapshotResult failure(String errorCode, String error) {
            return new SnapshotResult(false, errorCode, error, new JSONArray(), false);
        }
    }

    synchronized void clearCache() {
        for (NodeRef ref : refs.values()) {
            recycle(ref.node);
        }
        refs.clear();
    }

    synchronized NodeRef findRef(String windowId, String refName) {
        NodeRef ref = refs.get(refName);
        if (ref == null || !windowId.equals(ref.windowId)) {
            return null;
        }
        return ref;
    }

    SnapshotResult snapshot(String windowId, String roleFilter, String nameFilter,
            String automationIdFilter, int requestedDepth, int requestedElements) {
        clearCache();
        if (!automationConnected || uiAutomation == null) {
            return SnapshotResult.failure("automation_unavailable",
                    "UiAutomation is not connected");
        }

        int targetWindowId;
        try {
            targetWindowId = Integer.parseInt(windowId);
        } catch (NumberFormatException e) {
            return SnapshotResult.failure("element_stale", "windowId is not numeric");
        }
        int maxDepth = clamp(requestedDepth, 1, 12);
        int maxElements = clamp(requestedElements, 1, 300);

        List<AccessibilityWindowInfo> windows = null;
        AccessibilityNodeInfo root = null;
        try {
            windows = uiAutomation.getWindows();
            AccessibilityWindowInfo target = null;
            if (windows != null) {
                for (AccessibilityWindowInfo window : windows) {
                    if (window != null && window.getId() == targetWindowId
                            && (targetDisplayId == 0
                                    || DeviceState.windowDisplayId(window) == targetDisplayId)) {
                        target = window;
                        break;
                    }
                }
            }
            if (target == null) {
                return SnapshotResult.failure("element_stale", "window is no longer available");
            }
            root = target.getRoot();
            if (root == null || !root.refresh()) {
                recycle(root);
                root = null;
                return SnapshotResult.failure("element_stale", "window root is stale");
            }
        } catch (Throwable e) {
            recycle(root);
            root = null;
            return SnapshotResult.failure("snapshot_failed", safeMessage(e));
        } finally {
            if (windows != null) {
                for (AccessibilityWindowInfo window : windows) {
                    recycle(window);
                }
            }
        }

        JSONArray elements = new JSONArray();
        ArrayDeque<PendingNode> pending = new ArrayDeque<PendingNode>();
        pending.add(new PendingNode(root, 0));
        boolean truncated = false;
        int nextRef = 0;
        try {
            while (!pending.isEmpty()) {
                if (elements.length() >= maxElements) {
                    truncated = true;
                    recyclePending(pending);
                    break;
                }
                PendingNode item = pending.removeFirst();
                AccessibilityNodeInfo node = item.node;
                boolean retained = false;
                try {
                    NodeData data = readNode(node);
                    if (matches(data, roleFilter, nameFilter, automationIdFilter)) {
                        String refName = "e" + nextRef++;
                        JSONObject element = data.toJson(refName, windowId);
                        elements.put(element);
                        synchronized (this) {
                            refs.put(refName, new NodeRef(windowId, node));
                        }
                        retained = true;
                    }

                    if (item.depth < maxDepth) {
                        int childCount = safeChildCount(node);
                        for (int index = 0; index < childCount; index++) {
                            AccessibilityNodeInfo child = null;
                            try {
                                child = node.getChild(index);
                            } catch (Throwable ignored) {
                                // A node can disappear while a tree is being read.
                            }
                            if (child != null) {
                                pending.addLast(new PendingNode(child, item.depth + 1));
                            }
                        }
                    }
                } catch (Throwable ignored) {
                    // Keep the snapshot deterministic and continue with siblings.
                } finally {
                    if (!retained) {
                        recycle(node);
                    }
                }
            }
            if (elements.length() >= maxElements && !pending.isEmpty()) {
                truncated = true;
                recyclePending(pending);
            }
            return SnapshotResult.success(elements, truncated);
        } finally {
            recyclePending(pending);
        }
    }

    private static final class PendingNode {
        final AccessibilityNodeInfo node;
        final int depth;

        PendingNode(AccessibilityNodeInfo node, int depth) {
            this.node = node;
            this.depth = depth;
        }
    }

    private static final class NodeData {
        String role;
        String platformRole;
        String name;
        String value;
        String contentDescription;
        String automationId;
        boolean password;
        boolean offscreen;
        boolean enabled;
        boolean focused;
        boolean selected;
        boolean checked;
        Rect bounds;
        JSONArray actions;

        JSONObject toJson(String ref, String windowId) {
            JSONObject json = new JSONObject();
            put(json, "ref", ref);
            put(json, "windowId", windowId);
            put(json, "role", role);
            put(json, "platformRole", platformRole);
            put(json, "name", name);
            put(json, "value", value);
            put(json, "contentDesc", contentDescription);
            put(json, "automationId", automationId);
            put(json, "password", password);
            put(json, "offscreen", offscreen);
            put(json, "enabled", enabled);
            put(json, "focused", focused);
            put(json, "selected", selected);
            put(json, "checked", checked);
            JSONObject jsonBounds = new JSONObject();
            put(jsonBounds, "x", bounds.left);
            put(jsonBounds, "y", bounds.top);
            put(jsonBounds, "width", Math.max(0, bounds.right - bounds.left));
            put(jsonBounds, "height", Math.max(0, bounds.bottom - bounds.top));
            put(json, "bounds", jsonBounds);
            put(json, "actions", actions);
            return json;
        }
    }

    private static NodeData readNode(AccessibilityNodeInfo node) {
        NodeData data = new NodeData();
        String platformRole = node.getClassName() == null ? "" : node.getClassName().toString();
        boolean password = node.isPassword();
        String text = node.getText() == null ? "" : node.getText().toString();
        String contentDescription = node.getContentDescription() == null
                ? "" : node.getContentDescription().toString();
        String name = contentDescription.length() > 0 ? contentDescription : text;

        data.platformRole = platformRole;
        data.role = normalizeRole(platformRole);
        data.password = password;
        if (password) {
            data.name = "";
            data.value = "";
            data.contentDescription = "";
        } else {
            data.name = name;
            data.value = text;
            data.contentDescription = contentDescription;
        }
        String viewId = node.getViewIdResourceName();
        data.automationId = viewId == null ? "" : viewId;
        data.offscreen = !node.isVisibleToUser();
        data.enabled = node.isEnabled();
        data.focused = node.isFocused();
        data.selected = node.isSelected();
        data.checked = node.isChecked();
        data.bounds = new Rect();
        node.getBoundsInScreen(data.bounds);
        data.actions = actions(node.getActions());
        return data;
    }

    private static boolean matches(NodeData data, String roleFilter, String nameFilter,
            String automationIdFilter) {
        return contains(data.role, roleFilter)
                && contains(data.name, nameFilter)
                && contains(data.automationId, automationIdFilter);
    }

    private static boolean contains(String value, String filter) {
        return filter == null || filter.length() == 0
                || value.toLowerCase(Locale.US).contains(filter.toLowerCase(Locale.US));
    }

    private static String normalizeRole(String className) {
        String lower = className == null ? "" : className.toLowerCase(Locale.US);
        if (lower.contains("edittext")) {
            return "textbox";
        }
        if (lower.contains("checkbox")) {
            return "checkbox";
        }
        if (lower.contains("switch")) {
            return "switch";
        }
        if (lower.contains("imagebutton")) {
            return "button";
        }
        if (lower.contains("imageview")) {
            return "image";
        }
        if (lower.contains("button")) {
            return "button";
        }
        if (lower.contains("recyclerview") || lower.contains("listview")) {
            return "list";
        }
        if (lower.contains("scrollview")) {
            return "scroll";
        }
        if (lower.contains("webview")) {
            return "webview";
        }
        if (lower.contains("textview")) {
            return "text";
        }
        return "view";
    }

    private static JSONArray actions(int actionMask) {
        JSONArray result = new JSONArray();
        if ((actionMask & AccessibilityNodeInfo.ACTION_CLICK) != 0) {
            result.put("invoke");
        }
        if ((actionMask & AccessibilityNodeInfo.ACTION_SET_TEXT) != 0) {
            result.put("set_value");
        }
        if ((actionMask & AccessibilityNodeInfo.ACTION_LONG_CLICK) != 0) {
            result.put("long_press");
        }
        if ((actionMask & (AccessibilityNodeInfo.ACTION_SCROLL_FORWARD
                | AccessibilityNodeInfo.ACTION_SCROLL_BACKWARD)) != 0) {
            result.put("scroll");
        }
        return result;
    }

    private static int safeChildCount(AccessibilityNodeInfo node) {
        try {
            return Math.max(0, node.getChildCount());
        } catch (Throwable ignored) {
            return 0;
        }
    }

    private static int clamp(int value, int minimum, int maximum) {
        return Math.max(minimum, Math.min(maximum, value));
    }

    private static void recyclePending(ArrayDeque<PendingNode> pending) {
        while (!pending.isEmpty()) {
            recycle(pending.removeFirst().node);
        }
    }

    private static void recycle(AccessibilityNodeInfo node) {
        if (node != null) {
            try {
                node.recycle();
            } catch (Throwable ignored) {
                // The framework may have reclaimed this Binder object already.
            }
        }
    }

    private static void recycle(AccessibilityWindowInfo window) {
        if (window != null) {
            try {
                window.recycle();
            } catch (Throwable ignored) {
                // The framework may have reclaimed this Binder object already.
            }
        }
    }

    private static String safeMessage(Throwable throwable) {
        Throwable current = throwable;
        if (current.getCause() != null && current instanceof RuntimeException) {
            current = current.getCause();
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
}
