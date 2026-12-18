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

/** JNI entry points for the Go node library. */
public final class NativeNode {
    private static final boolean loaded;
    private static final String loadError;

    static {
        boolean success = false;
        String error = "";
        try {
            System.loadLibrary("gamnode");
            success = true;
        } catch (UnsatisfiedLinkError exception) {
            error = exception.getMessage() == null ? exception.toString() : exception.getMessage();
        }
        loaded = success;
        loadError = error;
    }

    private NativeNode() {
    }

    public static boolean isLoaded() {
        return loaded;
    }

    public static String getLoadError() {
        return loadError;
    }

    public static native String nativePair(String dataDir, String serverUrl, String pairToken,
            String deviceName, boolean allowInsecureHttp, String identityJson);

    public static native String nativeStart(String configJson);

    public static native String nativeStop();

    public static native String nativeStatus(String dataDir);

    public static native String nativeUpdateReadiness(String readinessJson);

    public static native String nativeSavePolicy(String dataDir, String policyJson);

    public static native String nativeReadPolicy(String dataDir);

    public static native String nativePolicyTemplate(String identityJson);

    public static native String nativeClearCredentials(String dataDir);

    public static native String nativeHasCredentials(String dataDir);
}
