/*
 * Copyright 2026 Gaoge Agent Machine contributors.
 * Licensed under the Apache License, Version 2.0.
 */
package com.gaoge.gam.node;

import android.Manifest;
import android.app.Activity;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.graphics.ImageFormat;
import android.graphics.SurfaceTexture;
import android.hardware.camera2.CameraAccessException;
import android.hardware.camera2.CameraCaptureSession;
import android.hardware.camera2.CameraCharacteristics;
import android.hardware.camera2.CameraDevice;
import android.hardware.camera2.CameraManager;
import android.hardware.camera2.CaptureRequest;
import android.hardware.camera2.params.StreamConfigurationMap;
import android.media.Image;
import android.media.ImageReader;
import android.os.Bundle;
import android.os.Handler;
import android.os.HandlerThread;
import android.util.Size;
import android.view.Surface;
import android.view.TextureView;
import android.view.View;
import android.widget.TextView;
import android.widget.Toast;

import com.google.zxing.BinaryBitmap;
import com.google.zxing.DecodeHintType;
import com.google.zxing.MultiFormatReader;
import com.google.zxing.NotFoundException;
import com.google.zxing.PlanarYUVLuminanceSource;
import com.google.zxing.Result;
import com.google.zxing.LuminanceSource;
import com.google.zxing.BarcodeFormat;
import com.google.zxing.common.HybridBinarizer;

import org.json.JSONObject;

import java.net.URI;
import java.time.Instant;
import java.time.OffsetDateTime;
import java.time.format.DateTimeParseException;
import java.util.Collections;
import java.util.EnumMap;
import java.util.Map;
import java.util.concurrent.atomic.AtomicBoolean;

/** Camera2 QR scanner for the short lived GAM pairing payload. */
public final class QrScanActivity extends Activity {
    public static final String EXTRA_SERVER_URL = "serverUrl";
    public static final String EXTRA_PAIR_TOKEN = "pairToken";
    public static final String EXTRA_EXPIRES_AT = "expiresAt";
    private static final int REQUEST_CAMERA = 3001;
    private final AtomicBoolean decoding = new AtomicBoolean();
    private final MultiFormatReader reader = new MultiFormatReader();
    private TextureView preview;
    private TextView hint;
    private CameraDevice camera;
    private CameraCaptureSession session;
    private ImageReader imageReader;
    private HandlerThread cameraThread;
    private Handler cameraHandler;
    private String cameraId;
    private final TextureView.SurfaceTextureListener textureListener = new TextureView.SurfaceTextureListener() {
        @Override public void onSurfaceTextureAvailable(SurfaceTexture surface, int width, int height) { openCamera(); }
        @Override public void onSurfaceTextureSizeChanged(SurfaceTexture surface, int width, int height) { }
        @Override public boolean onSurfaceTextureDestroyed(SurfaceTexture surface) { closeCamera(); return true; }
        @Override public void onSurfaceTextureUpdated(SurfaceTexture surface) { }
    };

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        getWindow().setFlags(android.view.WindowManager.LayoutParams.FLAG_SECURE,
                android.view.WindowManager.LayoutParams.FLAG_SECURE);
        setContentView(R.layout.activity_qr_scan);
        preview = findViewById(R.id.qr_preview);
        hint = findViewById(R.id.qr_scan_hint);
        findViewById(R.id.qr_scan_cancel).setOnClickListener(v -> finish());
        preview.setSurfaceTextureListener(textureListener);
    }

    @Override protected void onResume() {
        super.onResume();
        startCameraThread();
        if (preview.isAvailable()) openCamera();
        else preview.setSurfaceTextureListener(textureListener);
    }

    @Override protected void onPause() {
        closeCamera();
        stopCameraThread();
        super.onPause();
    }

    private void startCameraThread() {
        if (cameraThread != null) return;
        cameraThread = new HandlerThread("gam-qr-camera");
        cameraThread.start();
        cameraHandler = new Handler(cameraThread.getLooper());
    }

    private void stopCameraThread() {
        if (cameraThread == null) return;
        cameraThread.quitSafely();
        try { cameraThread.join(); } catch (InterruptedException ignored) { Thread.currentThread().interrupt(); }
        cameraThread = null;
        cameraHandler = null;
    }

    private void openCamera() {
        if (camera != null || cameraHandler == null) return;
        if (checkSelfPermission(Manifest.permission.CAMERA) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[]{Manifest.permission.CAMERA}, REQUEST_CAMERA);
            return;
        }
        try {
            CameraManager manager = (CameraManager) getSystemService(CAMERA_SERVICE);
            cameraId = null;
            String fallbackCameraId = null;
            for (String id : manager.getCameraIdList()) {
                CameraCharacteristics c = manager.getCameraCharacteristics(id);
                Integer facing = c.get(CameraCharacteristics.LENS_FACING);
                if (fallbackCameraId == null) fallbackCameraId = id;
                if (facing == null || facing == CameraCharacteristics.LENS_FACING_BACK) { cameraId = id; break; }
            }
            if (cameraId == null) cameraId = fallbackCameraId;
            if (cameraId == null) throw new CameraAccessException(CameraAccessException.CAMERA_ERROR);
            CameraCharacteristics characteristics = manager.getCameraCharacteristics(cameraId);
            StreamConfigurationMap map = characteristics.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP);
            Size output = chooseOutputSize(map == null ? null : map.getOutputSizes(ImageFormat.YUV_420_888));
            imageReader = ImageReader.newInstance(output.getWidth(), output.getHeight(), ImageFormat.YUV_420_888, 2);
            imageReader.setOnImageAvailableListener(this::decodeImage, cameraHandler);
            manager.openCamera(cameraId, new CameraDevice.StateCallback() {
                @Override public void onOpened(CameraDevice opened) { camera = opened; createSession(); }
                @Override public void onDisconnected(CameraDevice disconnected) { disconnected.close(); if (camera == disconnected) camera = null; }
                @Override public void onError(CameraDevice failed, int error) { failed.close(); if (camera == failed) camera = null; showError("无法打开相机"); }
            }, cameraHandler);
        } catch (Exception ex) { showError("无法打开相机"); }
    }

    private void createSession() {
        try {
            SurfaceTexture texture = preview.getSurfaceTexture();
            texture.setDefaultBufferSize(imageReader.getWidth(), imageReader.getHeight());
            Surface previewSurface = new Surface(texture);
            Surface imageSurface = imageReader.getSurface();
            camera.createCaptureSession(java.util.Arrays.asList(previewSurface, imageSurface), new CameraCaptureSession.StateCallback() {
                @Override public void onConfigured(CameraCaptureSession configured) {
                    session = configured;
                    try {
                        CaptureRequest.Builder request = camera.createCaptureRequest(CameraDevice.TEMPLATE_PREVIEW);
                        request.addTarget(previewSurface);
                        request.addTarget(imageSurface);
                        request.set(CaptureRequest.CONTROL_AF_MODE, CaptureRequest.CONTROL_AF_MODE_CONTINUOUS_PICTURE);
                        configured.setRepeatingRequest(request.build(), null, cameraHandler);
                    } catch (CameraAccessException ex) { showError("无法启动相机预览"); }
                }
                @Override public void onConfigureFailed(CameraCaptureSession failed) { showError("无法启动相机预览"); }
            }, cameraHandler);
        } catch (CameraAccessException ex) { showError("无法启动相机预览"); }
    }

    private Size chooseOutputSize(Size[] sizes) {
        if (sizes == null || sizes.length == 0) return new Size(640, 480);
        Size best = sizes[0];
        long bestDistance = Long.MAX_VALUE;
        for (Size candidate : sizes) {
            long distance = Math.abs((long) candidate.getWidth() * candidate.getHeight() - 1280L * 720L);
            if (distance < bestDistance && candidate.getWidth() <= 1920 && candidate.getHeight() <= 1080) {
                best = candidate;
                bestDistance = distance;
            }
        }
        return best;
    }

    private void decodeImage(ImageReader source) {
        Image image = source.acquireLatestImage();
        if (image == null || !decoding.compareAndSet(false, true)) { if (image != null) image.close(); return; }
        try {
            Image.Plane plane = image.getPlanes()[0];
            int width = image.getWidth();
            int height = image.getHeight();
            int rowStride = plane.getRowStride();
            byte[] data = new byte[rowStride * height];
            plane.getBuffer().rewind();
            plane.getBuffer().get(data, 0, Math.min(data.length, plane.getBuffer().remaining()));
            byte[] packed = new byte[width * height];
            for (int row = 0; row < height; row++) System.arraycopy(data, row * rowStride, packed, row * width, width);
            Result result = decode(packed, width, height);
            if (result != null) runOnUiThread(() -> accept(result.getText()));
        } catch (Exception ignored) {
            // Camera frames are untrusted input. Continue scanning after decode failures.
        } finally { image.close(); decoding.set(false); }
    }

    private Result decode(byte[] data, int width, int height) {
        Map<DecodeHintType, Object> hints = new EnumMap<>(DecodeHintType.class);
        hints.put(DecodeHintType.POSSIBLE_FORMATS, Collections.singletonList(BarcodeFormat.QR_CODE));
        hints.put(DecodeHintType.TRY_HARDER, Boolean.TRUE);
        reader.setHints(hints);
        byte[] rotatedData = data;
        int rotatedWidth = width;
        int rotatedHeight = height;
        for (int rotation = 0; rotation < 4; rotation++) {
            Result result = decodeLuminance(rotatedData, rotatedWidth, rotatedHeight);
            if (result != null) return result;
            rotatedData = rotateCounterClockwise(rotatedData, rotatedWidth, rotatedHeight);
            int previousWidth = rotatedWidth;
            rotatedWidth = rotatedHeight;
            rotatedHeight = previousWidth;
        }
        return null;
    }

    private Result decodeLuminance(byte[] data, int width, int height) {
        PlanarYUVLuminanceSource luminance = new PlanarYUVLuminanceSource(data, width, height, 0, 0, width, height, false);
        for (LuminanceSource source : new LuminanceSource[]{luminance, luminance.invert()}) {
            try {
                return reader.decodeWithState(new BinaryBitmap(new HybridBinarizer(source)));
            } catch (NotFoundException ignored) {
                reader.reset();
            }
        }
        return null;
    }

    private static byte[] rotateCounterClockwise(byte[] data, int width, int height) {
        byte[] rotated = new byte[data.length];
        for (int y = 0; y < height; y++) {
            for (int x = 0; x < width; x++) {
                rotated[(width - 1 - x) * height + y] = data[y * width + x];
            }
        }
        return rotated;
    }

    private void accept(String raw) {
        try {
            JSONObject payload = new JSONObject(raw);
            if (payload.optInt("v", -1) != 1 || !"gam-pair".equals(payload.optString("type"))) throw new IllegalArgumentException();
            String server = payload.optString("serverOrigin", "").trim();
            String token = payload.optString("pairingToken", "").trim();
            String expires = payload.optString("expiresAt", "").trim();
            URI uri = URI.create(server);
            if ((!("http".equalsIgnoreCase(uri.getScheme()) || "https".equalsIgnoreCase(uri.getScheme()))) || uri.getHost() == null || uri.getUserInfo() != null || uri.getQuery() != null || uri.getFragment() != null || (uri.getPath() != null && !uri.getPath().isEmpty() && !"/".equals(uri.getPath()))) throw new IllegalArgumentException();
            byte[] tokenBytes = java.util.Base64.getUrlDecoder().decode(token);
            if (tokenBytes.length != 32 || token.length() != 43) throw new IllegalArgumentException();
            Instant expiry = OffsetDateTime.parse(expires).toInstant();
            if (!expiry.isAfter(Instant.now())) throw new IllegalArgumentException();
            Intent result = new Intent().putExtra(EXTRA_SERVER_URL, server).putExtra(EXTRA_PAIR_TOKEN, token).putExtra(EXTRA_EXPIRES_AT, expires);
            setResult(RESULT_OK, result);
            finish();
        } catch (IllegalArgumentException | DateTimeParseException ex) { showError(getString(R.string.qr_scan_invalid)); }
    }

    private void showError(String message) { runOnUiThread(() -> { hint.setText(message); Toast.makeText(this, message, Toast.LENGTH_SHORT).show(); }); }

    private void closeCamera() {
        if (session != null) { session.close(); session = null; }
        if (camera != null) { camera.close(); camera = null; }
        if (imageReader != null) { imageReader.close(); imageReader = null; }
    }

    @Override public void onRequestPermissionsResult(int requestCode, String[] permissions, int[] grants) {
        super.onRequestPermissionsResult(requestCode, permissions, grants);
        if (requestCode == REQUEST_CAMERA && grants.length > 0 && grants[0] == PackageManager.PERMISSION_GRANTED) openCamera();
        else { Toast.makeText(this, R.string.qr_scan_camera_denied, Toast.LENGTH_LONG).show(); finish(); }
    }
}
