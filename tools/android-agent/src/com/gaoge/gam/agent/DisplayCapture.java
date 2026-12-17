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
import android.graphics.Bitmap;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.util.concurrent.TimeUnit;

/** Captures a bounded PNG from the selected display. */
final class DisplayCapture {
    private static final int MAX_PNG_BYTES = Framing.MAX_PAYLOAD_BYTES;
    private static final long SCREENCAP_TIMEOUT_MS = 5000L;

    private final UiAutomation uiAutomation;
    private final boolean automationConnected;
    private final VirtualDisplayHost virtualDisplay;
    private final int targetDisplayId;

    DisplayCapture(UiAutomation uiAutomation, boolean automationConnected) {
        this(uiAutomation, automationConnected, null, 0);
    }

    DisplayCapture(UiAutomation uiAutomation, boolean automationConnected,
            VirtualDisplayHost virtualDisplay, int targetDisplayId) {
        this.uiAutomation = uiAutomation;
        this.automationConnected = automationConnected;
        this.virtualDisplay = virtualDisplay;
        this.targetDisplayId = targetDisplayId;
    }

    static final class CaptureResult {
        final byte[] png;
        final int width;
        final int height;
        final String errorCode;
        final String error;

        private CaptureResult(byte[] png, int width, int height, String errorCode, String error) {
            this.png = png;
            this.width = width;
            this.height = height;
            this.errorCode = errorCode;
            this.error = error;
        }

        static CaptureResult success(byte[] png, int width, int height) {
            return new CaptureResult(png, width, height, null, null);
        }

        static CaptureResult failure(String errorCode, String error) {
            return new CaptureResult(null, 0, 0, errorCode, error);
        }
    }

    CaptureResult capture() {
        if (virtualDisplay != null) {
            CaptureResult result = virtualDisplay.capturePng(MAX_PNG_BYTES);
            if (result.png != null) {
                return result;
            }
            if ("virtual display has no frame yet".equals(result.error)) {
                return captureWithScreencap(targetDisplayId);
            }
            return result;
        }
        if (targetDisplayId != 0) {
            return captureWithScreencap(targetDisplayId);
        }
        if (automationConnected && uiAutomation != null) {
            try {
                Bitmap bitmap = uiAutomation.takeScreenshot();
                if (bitmap != null) {
                    try {
                        int width = bitmap.getWidth();
                        int height = bitmap.getHeight();
                        BoundedByteArrayOutputStream output =
                                new BoundedByteArrayOutputStream(MAX_PNG_BYTES);
                        if (bitmap.compress(Bitmap.CompressFormat.PNG, 100, output)) {
                            byte[] png = output.toByteArray();
                            if (isPng(png)) {
                                return CaptureResult.success(png, width, height);
                            }
                        }
                    } finally {
                        bitmap.recycle();
                    }
                }
            } catch (Throwable ignored) {
                // The screencap path below is the deliberate compatibility fallback.
            }
        }
        return captureWithScreencap(0);
    }

    private CaptureResult captureWithScreencap(int displayId) {
        Process process = null;
        Thread reader = null;
        BoundedByteArrayOutputStream output = new BoundedByteArrayOutputStream(MAX_PNG_BYTES);
        try {
            String[] command = displayId == 0
                    ? new String[]{"/system/bin/screencap", "-p"}
                    : new String[]{"/system/bin/screencap", "-p", "-d",
                            Integer.toString(displayId)};
            process = new ProcessBuilder(command)
                    .redirectErrorStream(false)
                    .start();
            final InputStream stdout = process.getInputStream();
            reader = new Thread(new Runnable() {
                @Override
                public void run() {
                    byte[] buffer = new byte[8192];
                    try {
                        int count;
                        while ((count = stdout.read(buffer)) >= 0) {
                            if (count > 0) {
                                output.writeBounded(buffer, 0, count);
                            }
                        }
                    } catch (IOException ignored) {
                        // The process is destroyed on timeout or may have closed stdout.
                    } finally {
                        try {
                            stdout.close();
                        } catch (IOException ignored) {
                            // Nothing to do.
                        }
                    }
                }
            }, "gam-screencap-reader");
            reader.setDaemon(true);
            reader.start();

            boolean exited = process.waitFor(SCREENCAP_TIMEOUT_MS, TimeUnit.MILLISECONDS);
            if (!exited) {
                process.destroy();
                return CaptureResult.failure("capture_failed", "screencap timed out");
            }
            if (reader != null) {
                reader.join(500L);
            }
            byte[] png = output.toByteArray();
            if (process.exitValue() != 0 || !isPng(png)) {
                return CaptureResult.failure("capture_failed", "screencap returned invalid PNG");
            }
            int width = pngWidth(png);
            int height = pngHeight(png);
            if (width <= 0 || height <= 0) {
                return CaptureResult.failure("capture_failed", "PNG dimensions are invalid");
            }
            return CaptureResult.success(png, width, height);
        } catch (InterruptedException e) {
            if (process != null) {
                process.destroy();
            }
            Thread.currentThread().interrupt();
            return CaptureResult.failure("capture_failed", "screencap interrupted");
        } catch (Throwable e) {
            if (process != null) {
                process.destroy();
            }
            return CaptureResult.failure("capture_failed", "screencap unavailable");
        } finally {
            if (reader != null && reader.isAlive() && process != null) {
                process.destroy();
            }
        }
    }

    private static boolean isPng(byte[] bytes) {
        return bytes != null && bytes.length >= 8
                && (bytes[0] & 0xff) == 0x89
                && (bytes[1] & 0xff) == 0x50
                && (bytes[2] & 0xff) == 0x4e
                && (bytes[3] & 0xff) == 0x47;
    }

    private static int pngWidth(byte[] bytes) {
        if (bytes.length < 24) {
            return 0;
        }
        return ((bytes[16] & 0xff) << 24)
                | ((bytes[17] & 0xff) << 16)
                | ((bytes[18] & 0xff) << 8)
                | (bytes[19] & 0xff);
    }

    private static int pngHeight(byte[] bytes) {
        if (bytes.length < 24) {
            return 0;
        }
        return ((bytes[20] & 0xff) << 24)
                | ((bytes[21] & 0xff) << 16)
                | ((bytes[22] & 0xff) << 8)
                | (bytes[23] & 0xff);
    }

    static final class BoundedByteArrayOutputStream extends ByteArrayOutputStream {
        private final int maximum;
        private boolean exceeded;

        BoundedByteArrayOutputStream(int maximum) {
            this.maximum = maximum;
        }

        @Override
        public synchronized void write(int value) {
            if (count >= maximum) {
                exceeded = true;
                return;
            }
            super.write(value);
        }

        @Override
        public synchronized void write(byte[] bytes, int offset, int length) {
            if (bytes == null || length <= 0 || count >= maximum) {
                if (length > 0 && count >= maximum) {
                    exceeded = true;
                }
                return;
            }
            int allowed = Math.min(length, maximum - count);
            super.write(bytes, offset, allowed);
            if (allowed != length) {
                exceeded = true;
            }
        }

        void writeBounded(byte[] bytes, int offset, int length) {
            write(bytes, offset, length);
        }

        @Override
        public synchronized byte[] toByteArray() {
            if (exceeded) {
                return new byte[0];
            }
            return super.toByteArray();
        }
    }
}
