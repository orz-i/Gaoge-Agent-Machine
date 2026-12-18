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

import android.app.admin.DevicePolicyManager;
import android.content.Context;
import android.content.pm.PackageManager;
import android.os.Build;

import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStreamReader;
import java.util.concurrent.TimeUnit;

/** Operator-visible capability checks. */
public final class DeviceCapabilities {
    public static final class Report {
        public final boolean accessibilityEnabled;
        public final boolean mediaProjectionActive;
        public final boolean canScreenshot;
        public final boolean isDeviceOwner;
        public final boolean shizukuInstalled;
        public final boolean suProbed;
        public final boolean suAvailable;

        private Report(boolean accessibilityEnabled, boolean mediaProjectionActive,
                boolean isDeviceOwner, boolean shizukuInstalled, boolean suProbed,
                boolean suAvailable) {
            this.accessibilityEnabled = accessibilityEnabled;
            this.mediaProjectionActive = mediaProjectionActive;
            this.canScreenshot = (Build.VERSION.SDK_INT >= 30 && accessibilityEnabled)
                    || mediaProjectionActive;
            this.isDeviceOwner = isDeviceOwner;
            this.shizukuInstalled = shizukuInstalled;
            this.suProbed = suProbed;
            this.suAvailable = suAvailable;
        }
    }

    private DeviceCapabilities() {
    }

    public static Report inspect(Context context) {
        DevicePolicyManager policy = (DevicePolicyManager) context.getSystemService(
                Context.DEVICE_POLICY_SERVICE);
        boolean deviceOwner = policy != null && policy.isDeviceOwnerApp(context.getPackageName());
        boolean shizuku;
        try {
            context.getPackageManager().getPackageInfo("moe.shizuku.privileged.api", 0);
            shizuku = true;
        } catch (PackageManager.NameNotFoundException exception) {
            shizuku = false;
        }
        return new Report(GamAccessibilityService.isConnected(),
                ScreenCaptureManager.isActive(), deviceOwner, shizuku, false, false);
    }

    public static boolean probeSu() {
        return runSu(new String[]{"su", "0", "id", "-u"})
                || runSu(new String[]{"su", "-c", "id -u"});
    }

    private static boolean runSu(String[] command) {
        Process process = null;
        try {
            process = new ProcessBuilder(command).redirectErrorStream(true).start();
            boolean finished = process.waitFor(2, TimeUnit.SECONDS);
            if (!finished) {
                process.destroyForcibly();
                return false;
            }
            String output = readOutput(process);
            return process.exitValue() == 0 && "0".equals(output.trim());
        } catch (IOException | InterruptedException exception) {
            if (exception instanceof InterruptedException) {
                Thread.currentThread().interrupt();
            }
            if (process != null) {
                process.destroyForcibly();
            }
            return false;
        }
    }

    private static String readOutput(Process process) throws IOException {
        StringBuilder output = new StringBuilder();
        try (BufferedReader reader = new BufferedReader(new InputStreamReader(
                process.getInputStream()))) {
            String line;
            while ((line = reader.readLine()) != null) {
                if (output.length() > 0) {
                    output.append('\n');
                }
                output.append(line);
            }
        }
        return output.toString();
    }
}
