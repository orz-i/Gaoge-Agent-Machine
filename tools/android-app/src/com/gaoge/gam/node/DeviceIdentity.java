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

import android.content.Context;
import android.os.Build;
import android.provider.Settings;
import android.system.ErrnoException;
import android.system.Os;

import org.json.JSONException;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.security.SecureRandom;
import java.util.UUID;

/** Stable identity and private data directory helpers. */
public final class DeviceIdentity {
    public static final String WORKER_VERSION = "android-app-1";

    private static final SecureRandom RANDOM = new SecureRandom();
    private static final String PROCESS_BOOT_ID = UUID.randomUUID().toString();
    private static String cachedWorkerSha256;

    private DeviceIdentity() {
    }

    public static String dataDir(Context context) throws IOException {
        File directory = new File(context.getFilesDir().getCanonicalFile(), "gam");
        if (!directory.exists() && !directory.mkdirs()) {
            throw new IOException("could not create private GAM directory");
        }
        try {
            Os.chmod(directory.getAbsolutePath(), 0700);
        } catch (ErrnoException exception) {
            throw new IOException("could not protect private GAM directory", exception);
        }
        return directory.getCanonicalPath();
    }

    public static JSONObject buildIdentityJson(Context context) throws IOException {
        String directory = dataDir(context);
        String androidId = Settings.Secure.getString(context.getContentResolver(),
                Settings.Secure.ANDROID_ID);
        String seed = androidId == null || androidId.length() == 0
                ? readOrCreateSeed(new File(directory, "node-seed")) : androidId;
        String machineId = "android-" + sha256Hex("gam.android.v1\n" + seed);
        String suffix = seed.length() <= 4 ? seed : seed.substring(seed.length() - 4);
        JSONObject identity = new JSONObject();
        put(identity, "machineId", machineId);
        put(identity, "serialSuffix", "..." + suffix);
        put(identity, "model", Build.MODEL == null ? "" : Build.MODEL);
        put(identity, "osVersion", Build.VERSION.RELEASE == null ? "" : Build.VERSION.RELEASE);
        put(identity, "sdkInt", Build.VERSION.SDK_INT);
        put(identity, "arch", architecture());
        put(identity, "buildFingerprint", Build.FINGERPRINT == null ? "" : Build.FINGERPRINT);
        put(identity, "securityPatch", Build.VERSION.SECURITY_PATCH == null
                ? "" : Build.VERSION.SECURITY_PATCH);
        put(identity, "bootId", readBootId());
        put(identity, "workerVersion", WORKER_VERSION);
        put(identity, "workerSha256", "sha256:" + workerSha256(context));
        put(identity, "uid", android.os.Process.myUid());
        return identity;
    }

    private static String readOrCreateSeed(File file) throws IOException {
        if (file.isFile()) {
            String existing = readText(file).trim();
            if (existing.matches("[0-9a-fA-F]{64}")) {
                return existing.toLowerCase();
            }
        }
        byte[] bytes = new byte[32];
        RANDOM.nextBytes(bytes);
        String seed = hex(bytes);
        try (FileOutputStream output = new FileOutputStream(file)) {
            output.write(seed.getBytes(StandardCharsets.US_ASCII));
            output.flush();
        }
        try {
            Os.chmod(file.getAbsolutePath(), 0600);
        } catch (ErrnoException exception) {
            throw new IOException("could not protect node seed", exception);
        }
        return seed;
    }

    private static String readBootId() {
        try {
            String value = readText(new File("/proc/sys/kernel/random/boot_id")).trim();
            return value.length() == 0 ? PROCESS_BOOT_ID : value;
        } catch (IOException exception) {
            return PROCESS_BOOT_ID;
        }
    }

    private static String workerSha256(Context context) throws IOException {
        synchronized (DeviceIdentity.class) {
            if (cachedWorkerSha256 == null) {
                cachedWorkerSha256 = sha256File(new File(context.getPackageCodePath()));
            }
            return cachedWorkerSha256;
        }
    }

    private static String architecture() {
        String abi = Build.SUPPORTED_ABIS.length == 0 ? "" : Build.SUPPORTED_ABIS[0];
        if (abi.startsWith("arm64")) {
            return "arm64";
        }
        if (abi.startsWith("x86_64")) {
            return "amd64";
        }
        if (abi.startsWith("armeabi")) {
            return "arm";
        }
        if (abi.startsWith("x86")) {
            return "386";
        }
        return "";
    }

    private static String sha256File(File file) throws IOException {
        MessageDigest digest = digest();
        byte[] buffer = new byte[8192];
        try (FileInputStream input = new FileInputStream(file)) {
            int count;
            while ((count = input.read(buffer)) != -1) {
                digest.update(buffer, 0, count);
            }
        }
        return hex(digest.digest());
    }

    private static String sha256Hex(String value) {
        MessageDigest digest = digest();
        return hex(digest.digest(value.getBytes(StandardCharsets.UTF_8)));
    }

    private static MessageDigest digest() {
        try {
            return MessageDigest.getInstance("SHA-256");
        } catch (NoSuchAlgorithmException exception) {
            throw new IllegalStateException(exception);
        }
    }

    private static String readText(File file) throws IOException {
        try (FileInputStream input = new FileInputStream(file);
                ByteArrayOutputStream output = new ByteArrayOutputStream()) {
            byte[] buffer = new byte[1024];
            int count;
            while ((count = input.read(buffer)) != -1) {
                output.write(buffer, 0, count);
            }
            return output.toString(StandardCharsets.UTF_8.name());
        }
    }

    private static String hex(byte[] bytes) {
        StringBuilder result = new StringBuilder(bytes.length * 2);
        for (byte value : bytes) {
            result.append(String.format("%02x", value & 0xff));
        }
        return result.toString();
    }

    private static void put(JSONObject object, String key, Object value) {
        try {
            object.put(key, value);
        } catch (JSONException exception) {
            throw new IllegalStateException(exception);
        }
    }
}
