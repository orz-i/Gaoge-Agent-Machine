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

import android.graphics.Bitmap;
import android.hardware.display.DisplayManager;
import android.hardware.display.VirtualDisplay;
import android.media.Image;
import android.media.ImageReader;
import android.media.projection.MediaProjection;
import android.os.Handler;
import android.os.HandlerThread;
import android.view.Surface;

import java.io.ByteArrayOutputStream;
import java.nio.ByteBuffer;

/** Single-use MediaProjection capture holder. */
public final class ScreenCaptureManager {
    private static MediaProjection projection;
    private static VirtualDisplay display;
    private static ImageReader reader;
    private static HandlerThread handlerThread;
    private static Handler handler;

    private ScreenCaptureManager() {
    }

    public static synchronized void attach(MediaProjection newProjection, int width, int height,
            int dpi) {
        stop();
        projection = newProjection;
        projection.registerCallback(new MediaProjection.Callback() {
            @Override
            public void onStop() {
                ScreenCaptureManager.stop();
            }
        }, null);
        handlerThread = new HandlerThread("gam-screen-capture");
        handlerThread.setDaemon(true);
        handlerThread.start();
        handler = new Handler(handlerThread.getLooper());
        reader = ImageReader.newInstance(width, height, android.graphics.PixelFormat.RGBA_8888, 2);
        display = projection.createVirtualDisplay("GAM Screen Capture", width, height, dpi,
                DisplayManager.VIRTUAL_DISPLAY_FLAG_AUTO_MIRROR, reader.getSurface(), null, handler);
    }

    public static synchronized boolean isActive() {
        return projection != null && display != null && reader != null;
    }

    public static synchronized CaptureOutcome capturePng(int maxBytes) {
        if (!isActive()) {
            return failure("capability_unavailable", "MediaProjection is not active");
        }
        Image image = null;
        Bitmap padded = null;
        Bitmap bitmap = null;
        try {
            image = reader.acquireLatestImage();
            if (image == null) {
                return failure("capture_not_ready", "screen capture has no frame yet");
            }
            Image.Plane plane = image.getPlanes()[0];
            int width = image.getWidth();
            int height = image.getHeight();
            int pixelStride = plane.getPixelStride();
            int rowStride = plane.getRowStride();
            int paddedWidth = rowStride / pixelStride;
            ByteBuffer source = plane.getBuffer().duplicate();
            source.rewind();
            padded = Bitmap.createBitmap(paddedWidth, height, Bitmap.Config.ARGB_8888);
            padded.copyPixelsFromBuffer(source);
            bitmap = Bitmap.createBitmap(padded, 0, 0, width, height);
            ByteArrayOutputStream output = new ByteArrayOutputStream();
            boolean compressed = bitmap.compress(Bitmap.CompressFormat.PNG, 100,
                    new LimitedOutputStream(output, maxBytes));
            if (!compressed || output.size() > maxBytes) {
                return failure("capture_too_large", "PNG exceeds the payload limit");
            }
            return new CaptureOutcome(output.toByteArray(), width, height, null, null);
        } catch (RuntimeException exception) {
            return failure("capture_failed", exception.getMessage() == null
                    ? "screen capture failed" : exception.getMessage());
        } finally {
            if (bitmap != null) {
                bitmap.recycle();
            }
            if (padded != null) {
                padded.recycle();
            }
            if (image != null) {
                image.close();
            }
        }
    }

    public static synchronized void stop() {
        if (display != null) {
            display.release();
            display = null;
        }
        if (reader != null) {
            reader.close();
            reader = null;
        }
        if (projection != null) {
            MediaProjection active = projection;
            projection = null;
            active.stop();
        }
        if (handlerThread != null) {
            handlerThread.quitSafely();
            handlerThread = null;
            handler = null;
        }
    }

    private static CaptureOutcome failure(String code, String message) {
        return new CaptureOutcome(null, 0, 0, code, message);
    }

    public static final class CaptureOutcome {
        public final byte[] png;
        public final int width;
        public final int height;
        public final String errorCode;
        public final String error;

        public CaptureOutcome(byte[] png, int width, int height, String errorCode, String error) {
            this.png = png;
            this.width = width;
            this.height = height;
            this.errorCode = errorCode;
            this.error = error;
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
                throw new OutputLimitException();
            }
            output.write(value);
        }

        @Override
        public void write(byte[] bytes, int offset, int length) {
            if (length > limit - output.size()) {
                throw new OutputLimitException();
            }
            output.write(bytes, offset, length);
        }
    }

    public static final class OutputLimitException extends RuntimeException {
    }
}
