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

import android.content.Context;
import android.content.ContextWrapper;
import android.graphics.Bitmap;
import android.graphics.PixelFormat;
import android.hardware.display.DisplayManager;
import android.hardware.display.VirtualDisplay;
import android.media.Image;
import android.media.ImageReader;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.Process;
import java.io.IOException;
import java.lang.reflect.Method;
import java.nio.ByteBuffer;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;

/** Owns a virtual display and captures frames from its ImageReader surface. */
final class VirtualDisplayHost implements AutoCloseable {
    private static final int MAX_CAPTURE_WAIT_MS = 1000;
    private static final int VIRTUAL_DISPLAY_FLAG_DESTROY_CONTENT_ON_REMOVAL = 1 << 8;
    private static final int VIRTUAL_DISPLAY_FLAG_SUPPORTS_TOUCH = 1 << 6;
    private static final int VIRTUAL_DISPLAY_FLAG_TRUSTED = 1 << 10;
    private static final String DISPLAY_NAME = "Gaoge Agent Display";

    private final Object stateLock = new Object();
    private final int width;
    private final int height;
    private final int dpi;
    private final int displayId;
    private final HandlerThread handlerThread;
    private final ImageReader imageReader;
    private final VirtualDisplay virtualDisplay;

    private CountDownLatch pendingCapture;
    private DisplayCapture.CaptureResult latestCapture;
    private boolean closed;

    VirtualDisplayHost(int width, int height, int dpi) throws IOException {
        this.width = width;
        this.height = height;
        this.dpi = dpi;

        HandlerThread thread = new HandlerThread("gam-virtual-display");
        thread.setDaemon(true);
        ImageReader reader = null;
        VirtualDisplay display = null;
        try {
            thread.start();
            reader = ImageReader.newInstance(width, height, PixelFormat.RGBA_8888, 2);
            reader.setOnImageAvailableListener(new ImageReader.OnImageAvailableListener() {
                @Override
                public void onImageAvailable(ImageReader source) {
                    signalImageAvailable();
                }
            }, new Handler(thread.getLooper()));

            DisplayManager displayManager = getDisplayManager();
            int baseFlags = DisplayManager.VIRTUAL_DISPLAY_FLAG_PUBLIC
                    | DisplayManager.VIRTUAL_DISPLAY_FLAG_OWN_CONTENT_ONLY
                    | VIRTUAL_DISPLAY_FLAG_DESTROY_CONTENT_ON_REMOVAL;
            int trustedFlags = baseFlags | VIRTUAL_DISPLAY_FLAG_TRUSTED
                    | VIRTUAL_DISPLAY_FLAG_SUPPORTS_TOUCH;
            try {
                display = displayManager.createVirtualDisplay(DISPLAY_NAME, width, height, dpi,
                        reader.getSurface(), trustedFlags);
            } catch (SecurityException e) {
                display = displayManager.createVirtualDisplay(DISPLAY_NAME, width, height, dpi,
                        reader.getSurface(), baseFlags);
            }
            if (display == null || display.getDisplay() == null) {
                throw new IOException("virtual display creation returned no display");
            }
            int createdDisplayId = display.getDisplay().getDisplayId();
            if (createdDisplayId <= 0) {
                throw new IOException("virtual display has an invalid display id");
            }
            this.handlerThread = thread;
            this.imageReader = reader;
            this.virtualDisplay = display;
            this.displayId = createdDisplayId;
        } catch (Throwable e) {
            release(display, reader, thread);
            if (e instanceof IOException) {
                throw (IOException) e;
            }
            throw new IOException("virtual display creation failed", e);
        }
    }

    int getDisplayId() {
        return displayId;
    }

    int width() {
        return width;
    }

    int height() {
        return height;
    }

    int dpi() {
        return dpi;
    }

    DisplayCapture.CaptureResult capturePng(int maxBytes) {
        DisplayCapture.CaptureResult cached;
        CountDownLatch waitForImage = null;
        synchronized (stateLock) {
            if (closed) {
                return DisplayCapture.CaptureResult.failure("capture_failed",
                        "virtual display is closed");
            }
            if (latestCapture != null && latestCapture.png.length > maxBytes) {
                return DisplayCapture.CaptureResult.failure("capture_failed",
                        "virtual display PNG exceeds the payload limit");
            }
            cached = latestCapture;
            if (cached == null) {
                waitForImage = new CountDownLatch(1);
                pendingCapture = waitForImage;
            }
        }

        Image image = null;
        try {
            image = imageReader.acquireLatestImage();
            if (image == null && cached == null) {
                try {
                    waitForImage.await(MAX_CAPTURE_WAIT_MS, TimeUnit.MILLISECONDS);
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    return DisplayCapture.CaptureResult.failure("capture_failed",
                            "virtual display capture interrupted");
                }
                image = imageReader.acquireLatestImage();
            }
            if (image == null) {
                synchronized (stateLock) {
                    if (latestCapture == null) {
                        return DisplayCapture.CaptureResult.failure("capture_failed",
                                "virtual display has no frame yet");
                    }
                    return latestCapture.png.length > maxBytes
                            ? DisplayCapture.CaptureResult.failure("capture_failed",
                                    "virtual display PNG exceeds the payload limit")
                            : latestCapture;
                }
            }
            DisplayCapture.CaptureResult captured = encodeImage(image, maxBytes);
            if (captured.png != null) {
                synchronized (stateLock) {
                    latestCapture = captured;
                }
            }
            return captured;
        } catch (Throwable e) {
            return DisplayCapture.CaptureResult.failure("capture_failed",
                    "virtual display image could not be read");
        } finally {
            if (image != null) {
                image.close();
            }
            if (waitForImage != null) {
                synchronized (stateLock) {
                    if (pendingCapture == waitForImage) {
                        pendingCapture = null;
                    }
                }
            }
        }
    }

    private DisplayCapture.CaptureResult encodeImage(Image image, int maxBytes) {
        Bitmap bitmap = null;
        try {
            int imageWidth = image.getWidth();
            int imageHeight = image.getHeight();
            Image.Plane[] planes = image.getPlanes();
            if (imageWidth <= 0 || imageHeight <= 0 || planes == null || planes.length == 0) {
                return DisplayCapture.CaptureResult.failure("capture_failed",
                        "virtual display image is invalid");
            }
            Image.Plane plane = planes[0];
            int pixelStride = plane.getPixelStride();
            int rowStride = plane.getRowStride();
            if (pixelStride != 4) {
                return DisplayCapture.CaptureResult.failure("capture_failed",
                        "virtual display image has an unsupported pixel stride");
            }
            int rowBytes = pixelStride * imageWidth;
            int rowPadding = rowStride - rowBytes;
            if (rowPadding < 0) {
                return DisplayCapture.CaptureResult.failure("capture_failed",
                        "virtual display image has an invalid row stride");
            }
            int sourceRowStride = rowBytes + rowPadding;

            ByteBuffer source = plane.getBuffer().duplicate();
            long requiredBytes = (long) sourceRowStride * (imageHeight - 1) + rowBytes;
            if (source.remaining() < requiredBytes) {
                return DisplayCapture.CaptureResult.failure("capture_failed",
                        "virtual display image buffer is incomplete");
            }
            ByteBuffer pixels = ByteBuffer.allocate(rowBytes * imageHeight);
            byte[] row = new byte[rowBytes];
            int initialPosition = source.position();
            for (int rowIndex = 0; rowIndex < imageHeight; rowIndex++) {
                source.position(initialPosition + rowIndex * sourceRowStride);
                source.get(row);
                pixels.put(row);
            }
            pixels.flip();

            bitmap = Bitmap.createBitmap(imageWidth, imageHeight, Bitmap.Config.ARGB_8888);
            bitmap.copyPixelsFromBuffer(pixels);
            DisplayCapture.BoundedByteArrayOutputStream output =
                    new DisplayCapture.BoundedByteArrayOutputStream(maxBytes);
            if (!bitmap.compress(Bitmap.CompressFormat.PNG, 100, output)) {
                return DisplayCapture.CaptureResult.failure("capture_failed",
                        "virtual display PNG compression failed");
            }
            byte[] png = output.toByteArray();
            if (png.length == 0) {
                return DisplayCapture.CaptureResult.failure("capture_failed",
                        "virtual display PNG exceeds the payload limit");
            }
            return DisplayCapture.CaptureResult.success(png, imageWidth, imageHeight);
        } catch (Throwable e) {
            return DisplayCapture.CaptureResult.failure("capture_failed",
                    "virtual display image could not be encoded");
        } finally {
            if (bitmap != null) {
                bitmap.recycle();
            }
        }
    }

    private void signalImageAvailable() {
        synchronized (stateLock) {
            if (pendingCapture != null) {
                pendingCapture.countDown();
            }
        }
    }

    @Override
    public void close() {
        CountDownLatch waitForImage;
        synchronized (stateLock) {
            if (closed) {
                return;
            }
            closed = true;
            waitForImage = pendingCapture;
            pendingCapture = null;
        }
        if (waitForImage != null) {
            waitForImage.countDown();
        }
        release(virtualDisplay, imageReader, handlerThread);
    }

    private static DisplayManager getDisplayManager() throws IOException {
        try {
            Class<?> activityThreadClass = Class.forName("android.app.ActivityThread");
            Method systemMain = activityThreadClass.getDeclaredMethod("systemMain");
            systemMain.setAccessible(true);
            Object activityThread = systemMain.invoke(null);
            Method getSystemContext = activityThreadClass.getDeclaredMethod("getSystemContext");
            getSystemContext.setAccessible(true);
            Context context = (Context) getSystemContext.invoke(activityThread);
            if (Process.myUid() == Process.SHELL_UID) {
                // getSystemContext() reports package "android" (UID 1000), which
                // DisplayManagerService rejects for UID 2000 shell callers.
                try {
                    context = context.createPackageContext("com.android.shell",
                            Context.CONTEXT_IGNORE_SECURITY);
                } catch (Throwable ignored) {
                    context = new ContextWrapper(context) {
                        @Override
                        public String getPackageName() {
                            return "com.android.shell";
                        }

                        @Override
                        public String getOpPackageName() {
                            return "com.android.shell";
                        }

                        @Override
                        public String getAttributionTag() {
                            return null;
                        }
                    };
                }
            }
            DisplayManager displayManager = context.getSystemService(DisplayManager.class);
            if (displayManager == null) {
                throw new IllegalStateException("DisplayManager is unavailable");
            }
            return displayManager;
        } catch (Throwable e) {
            throw new IOException("system DisplayManager is unavailable", e);
        }
    }

    private static void release(VirtualDisplay display, ImageReader reader,
            HandlerThread thread) {
        if (display != null) {
            try {
                display.release();
            } catch (Throwable ignored) {
                // Cleanup continues for the remaining display resources.
            }
        }
        if (reader != null) {
            try {
                reader.close();
            } catch (Throwable ignored) {
                // Cleanup continues for the handler thread.
            }
        }
        if (thread != null) {
            try {
                thread.quitSafely();
            } catch (Throwable ignored) {
                thread.quit();
            }
            try {
                thread.join(1000L);
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
            }
        }
    }
}
