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

import android.Manifest;
import android.app.Activity;
import android.content.BroadcastReceiver;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.graphics.Rect;
import android.media.projection.MediaProjectionManager;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.util.DisplayMetrics;
import android.view.View;
import android.view.WindowInsets;
import android.view.WindowMetrics;
import android.widget.Button;
import android.widget.EditText;
import android.widget.ScrollView;
import android.widget.Switch;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONObject;

import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * Operator UI for the standalone on-device GAM Android node (L0 app_sandbox).
 * All native calls, file I/O, and network operations execute off the UI thread.
 */
public final class MainActivity extends Activity {
    private static final int REQ_MEDIA_PROJECTION = 1001;
    private static final int REQ_POST_NOTIFICATIONS = 1002;
    private static final String PREFS_NAME = "gam_node_ui_prefs";
    private static final String PREF_SERVER_URL = "server_url";
    private static final String PREF_DEVICE_NAME = "device_name";
    private static final String PREF_ALLOW_HTTP = "allow_http";

    private final ExecutorService executor = Executors.newSingleThreadExecutor(r -> {
        Thread thread = new Thread(r, "gam-ui-worker");
        thread.setDaemon(true);
        return thread;
    });
    private final Handler mainHandler = new Handler(Looper.getMainLooper());

    private TextView badgeRunState;
    private TextView txtStatusSummary;
    private TextView bannerError;
    private TextView bannerFeedback;
    private TextView txtPairSummary;
    private EditText inputServerUrl;
    private EditText inputPairToken;
    private EditText inputDeviceName;
    private Switch switchAllowHttp;
    private Button btnPair;
    private Button btnClearCreds;
    private Button btnToggleNode;
    private TextView txtPermSummary;
    private Button btnProjection;
    private Button btnRequestNotif;
    private Button btnProbePrivilege;
    private TextView txtPrivilegeReport;
    private TextView txtMachineId;
    private TextView txtBuildFp;
    private TextView txtWorkerSha;
    private TextView bannerZeroGrants;
    private TextView txtPolicyMeta;
    private EditText inputPolicy;

    private volatile boolean nodeRunning;
    private volatile boolean suProbed;
    private volatile boolean suAvailable;
    private volatile String cachedIdentityJson = "";
    private boolean receiverRegistered;

    private final BroadcastReceiver statusReceiver = new BroadcastReceiver() {
        @Override
        public void onReceive(Context context, Intent intent) {
            refreshState(false);
        }
    };

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        setContentView(R.layout.activity_main);
        applySystemBarInsets();
        bindViews();
        restoreNonSensitivePrefs();
        bindActions();
        refreshState(true);
    }

    @Override
    protected void onStart() {
        super.onStart();
        IntentFilter filter = new IntentFilter(GamNodeService.ACTION_BROADCAST_STATUS);
        if (Build.VERSION.SDK_INT >= 33) {
            registerReceiver(statusReceiver, filter, Context.RECEIVER_NOT_EXPORTED);
        } else {
            registerReceiver(statusReceiver, filter);
        }
        receiverRegistered = true;
    }

    @Override
    protected void onResume() {
        super.onResume();
        refreshState(false);
    }

    @Override
    protected void onStop() {
        if (receiverRegistered) {
            unregisterReceiver(statusReceiver);
            receiverRegistered = false;
        }
        super.onStop();
    }

    @Override
    protected void onDestroy() {
        inputPairToken.setText("");
        executor.shutdownNow();
        super.onDestroy();
    }

    @SuppressWarnings("deprecation")
    private void applySystemBarInsets() {
        ScrollView root = findViewById(R.id.root_scroll);
        root.setOnApplyWindowInsetsListener((view, insets) -> {
            int top;
            int bottom;
            int left;
            int right;
            if (Build.VERSION.SDK_INT >= 30) {
                android.graphics.Insets bars = insets.getInsets(WindowInsets.Type.systemBars());
                top = bars.top;
                bottom = bars.bottom;
                left = bars.left;
                right = bars.right;
            } else {
                top = insets.getSystemWindowInsetTop();
                bottom = insets.getSystemWindowInsetBottom();
                left = insets.getSystemWindowInsetLeft();
                right = insets.getSystemWindowInsetRight();
            }
            view.setPadding(left, top, right, bottom);
            return insets;
        });
    }

    private void bindViews() {
        badgeRunState = findViewById(R.id.badge_run_state);
        txtStatusSummary = findViewById(R.id.txt_status_summary);
        bannerError = findViewById(R.id.banner_error);
        bannerFeedback = findViewById(R.id.banner_feedback);
        txtPairSummary = findViewById(R.id.txt_pair_summary);
        inputServerUrl = findViewById(R.id.input_server_url);
        inputPairToken = findViewById(R.id.input_pair_token);
        inputDeviceName = findViewById(R.id.input_device_name);
        switchAllowHttp = findViewById(R.id.switch_allow_http);
        btnPair = findViewById(R.id.btn_pair);
        btnClearCreds = findViewById(R.id.btn_clear_creds);
        btnToggleNode = findViewById(R.id.btn_toggle_node);
        txtPermSummary = findViewById(R.id.txt_perm_summary);
        btnProjection = findViewById(R.id.btn_projection);
        btnRequestNotif = findViewById(R.id.btn_request_notif);
        btnProbePrivilege = findViewById(R.id.btn_probe_privilege);
        txtPrivilegeReport = findViewById(R.id.txt_privilege_report);
        txtMachineId = findViewById(R.id.txt_machine_id);
        txtBuildFp = findViewById(R.id.txt_build_fp);
        txtWorkerSha = findViewById(R.id.txt_worker_sha);
        bannerZeroGrants = findViewById(R.id.banner_zero_grants);
        txtPolicyMeta = findViewById(R.id.txt_policy_meta);
        inputPolicy = findViewById(R.id.input_policy);
    }

    private void restoreNonSensitivePrefs() {
        SharedPreferences prefs = getSharedPreferences(PREFS_NAME, MODE_PRIVATE);
        inputServerUrl.setText(prefs.getString(PREF_SERVER_URL, ""));
        String defaultName = Build.MODEL != null && !Build.MODEL.isEmpty() ? Build.MODEL : "Android";
        inputDeviceName.setText(prefs.getString(PREF_DEVICE_NAME, defaultName));
        switchAllowHttp.setChecked(prefs.getBoolean(PREF_ALLOW_HTTP, false));
    }

    private void saveNonSensitivePrefs(String serverUrl, String deviceName, boolean allowHttp) {
        getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit()
                .putString(PREF_SERVER_URL, serverUrl)
                .putString(PREF_DEVICE_NAME, deviceName)
                .putBoolean(PREF_ALLOW_HTTP, allowHttp)
                .apply();
    }

    private void bindActions() {
        findViewById(R.id.btn_refresh).setOnClickListener(v -> {
            clearBanners();
            refreshState(false);
        });
        btnPair.setOnClickListener(v -> handlePair());
        btnClearCreds.setOnClickListener(v -> handleClearCredentials());
        btnToggleNode.setOnClickListener(v -> handleToggleNode());
        findViewById(R.id.btn_open_a11y).setOnClickListener(v -> openAccessibilitySettings());
        btnProjection.setOnClickListener(v -> handleProjectionToggle());
        btnRequestNotif.setOnClickListener(v -> requestNotificationPermission());
        btnProbePrivilege.setOnClickListener(v -> handleProbePrivilege());

        findViewById(R.id.btn_copy_machine_id).setOnClickListener(v ->
                copyText("Machine ID", txtMachineId.getText().toString()));
        findViewById(R.id.btn_copy_build_fp).setOnClickListener(v ->
                copyText("Build Fingerprint", txtBuildFp.getText().toString()));
        findViewById(R.id.btn_copy_worker_sha).setOnClickListener(v ->
                copyText("Worker SHA-256", txtWorkerSha.getText().toString()));

        findViewById(R.id.btn_fill_template).setOnClickListener(v -> loadPolicyTemplate(false));
        findViewById(R.id.btn_copy_template).setOnClickListener(v -> loadPolicyTemplate(true));
        findViewById(R.id.btn_reload_policy).setOnClickListener(v -> {
            clearBanners();
            refreshState(true);
        });
        findViewById(R.id.btn_save_policy).setOnClickListener(v -> handleSavePolicy());
    }

    private void handlePair() {
        clearBanners();
        String serverUrl = inputServerUrl.getText().toString().trim();
        String pairToken = inputPairToken.getText().toString().trim();
        String deviceName = inputDeviceName.getText().toString().trim();
        boolean allowHttp = switchAllowHttp.isChecked();
        inputPairToken.setText("");

        if (serverUrl.isEmpty() || pairToken.isEmpty()) {
            showError("请填写服务端地址和一次性配对令牌。");
            return;
        }
        if (!NativeNode.isLoaded()) {
            showError("原生内核未加载：" + NativeNode.getLoadError());
            return;
        }
        saveNonSensitivePrefs(serverUrl, deviceName, allowHttp);
        btnPair.setEnabled(false);
        executor.execute(() -> {
            try {
                String dataDir = DeviceIdentity.dataDir(getApplicationContext());
                String identityJson = DeviceIdentity.buildIdentityJson(getApplicationContext()).toString();
                String raw = NativeNode.nativePair(dataDir, serverUrl, pairToken, deviceName, allowHttp, identityJson);
                JSONObject env = new JSONObject(raw);
                boolean ok = env.optBoolean("ok", false);
                String err = env.optString("error", "配对失败");
                JSONObject data = env.optJSONObject("data");
                String nodeId = data != null ? data.optString("nodePublicId", "") : "";
                mainHandler.post(() -> {
                    btnPair.setEnabled(true);
                    if (ok) {
                        showFeedback("配对成功，节点 ID：" + nodeId + "。请确认策略授权后启动节点。");
                        refreshState(false);
                    } else {
                        showError(err);
                    }
                });
            } catch (Exception ex) {
                postErrorAndEnable("配对异常：" + safeMessage(ex), btnPair);
            }
        });
    }

    private void handleClearCredentials() {
        clearBanners();
        if (!NativeNode.isLoaded()) {
            showError("原生内核未加载：" + NativeNode.getLoadError());
            return;
        }
        executor.execute(() -> {
            try {
                String dataDir = DeviceIdentity.dataDir(getApplicationContext());
                JSONObject env = new JSONObject(NativeNode.nativeClearCredentials(dataDir));
                boolean ok = env.optBoolean("ok", false);
                String err = env.optString("error", "清除凭据失败");
                mainHandler.post(() -> {
                    if (ok) {
                        showFeedback("已清除本地隧道凭据。");
                        refreshState(false);
                    } else {
                        showError(err);
                    }
                });
            } catch (Exception ex) {
                mainHandler.post(() -> showError("清除凭据异常：" + safeMessage(ex)));
            }
        });
    }

    private void handleToggleNode() {
        clearBanners();
        if (nodeRunning) {
            GamNodeService.stopNode(getApplicationContext());
            showFeedback("已发送停止节点指令。");
            mainHandler.postDelayed(() -> refreshState(false), 300);
            return;
        }
        if (!NativeNode.isLoaded()) {
            showError("原生内核未加载：" + NativeNode.getLoadError());
            return;
        }
        boolean allowHttp = switchAllowHttp.isChecked();
        saveNonSensitivePrefs(
                inputServerUrl.getText().toString().trim(),
                inputDeviceName.getText().toString().trim(),
                allowHttp);
        GamNodeService.startNode(getApplicationContext(), allowHttp);
        showFeedback("正在启动前台节点服务…");
        mainHandler.postDelayed(() -> refreshState(false), 500);
    }

    private void openAccessibilitySettings() {
        try {
            Intent intent = new Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS);
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
            startActivity(intent);
        } catch (Exception ex) {
            showError("无法打开系统无障碍设置：" + safeMessage(ex));
        }
    }

    @SuppressWarnings("deprecation")
    private void handleProjectionToggle() {
        clearBanners();
        if (ScreenCaptureManager.isActive()) {
            ScreenCaptureManager.stop();
            showFeedback("已停止单次屏幕捕获会话。");
            refreshState(false);
            return;
        }
        MediaProjectionManager mgr = (MediaProjectionManager) getSystemService(Context.MEDIA_PROJECTION_SERVICE);
        if (mgr == null) {
            showError("当前设备不支持 MediaProjection。");
            return;
        }
        startActivityForResult(mgr.createScreenCaptureIntent(), REQ_MEDIA_PROJECTION);
    }

    private void requestNotificationPermission() {
        if (Build.VERSION.SDK_INT >= 33) {
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, REQ_POST_NOTIFICATIONS);
        }
    }

    private void handleProbePrivilege() {
        clearBanners();
        btnProbePrivilege.setEnabled(false);
        txtPrivilegeReport.setText("正在按需探测特权环境…");
        executor.execute(() -> {
            boolean foundSu = DeviceCapabilities.probeSu();
            suProbed = true;
            suAvailable = foundSu;
            mainHandler.post(() -> {
                btnProbePrivilege.setEnabled(true);
                refreshState(false);
            });
        });
    }

    private void loadPolicyTemplate(boolean copyToClipboard) {
        clearBanners();
        if (!NativeNode.isLoaded()) {
            showError("原生内核未加载：" + NativeNode.getLoadError());
            return;
        }
        executor.execute(() -> {
            try {
                String identityJson = cachedIdentityJson;
                if (identityJson.isEmpty()) {
                    identityJson = DeviceIdentity.buildIdentityJson(getApplicationContext()).toString();
                    cachedIdentityJson = identityJson;
                }
                JSONObject env = new JSONObject(NativeNode.nativePolicyTemplate(identityJson));
                boolean ok = env.optBoolean("ok", false);
                String err = env.optString("error", "生成模板失败");
                JSONObject data = env.optJSONObject("data");
                String policy = data != null ? data.optString("policy", "") : "";
                mainHandler.post(() -> {
                    if (!ok) {
                        showError(err);
                        return;
                    }
                    inputPolicy.setText(policy);
                    if (copyToClipboard) {
                        copyText("只读策略模板", policy);
                    } else {
                        showFeedback("已填入只读策略模板，请核对后点击“校验并保存策略”。");
                    }
                });
            } catch (Exception ex) {
                mainHandler.post(() -> showError("生成策略模板异常：" + safeMessage(ex)));
            }
        });
    }

    private void handleSavePolicy() {
        clearBanners();
        if (!NativeNode.isLoaded()) {
            showError("原生内核未加载：" + NativeNode.getLoadError());
            return;
        }
        String rawPolicy = inputPolicy.getText().toString();
        executor.execute(() -> {
            try {
                String dataDir = DeviceIdentity.dataDir(getApplicationContext());
                JSONObject env = new JSONObject(NativeNode.nativeSavePolicy(dataDir, rawPolicy));
                boolean ok = env.optBoolean("ok", false);
                String err = env.optString("error", "保存策略失败");
                JSONObject data = env.optJSONObject("data");
                int grants = data != null ? data.optInt("grants", 0) : 0;
                mainHandler.post(() -> {
                    if (ok) {
                        showFeedback("策略校验通过并已原子保存，共 " + grants + " 条设备授权。");
                        refreshState(false);
                    } else {
                        showError("策略校验失败（原有策略未被覆盖）：" + err);
                    }
                });
            } catch (Exception ex) {
                mainHandler.post(() -> showError("保存策略异常：" + safeMessage(ex)));
            }
        });
    }

    private void refreshState(boolean reloadPolicy) {
        executor.execute(() -> {
            try {
                Context appCtx = getApplicationContext();
                String dataDir = DeviceIdentity.dataDir(appCtx);
                JSONObject identity = DeviceIdentity.buildIdentityJson(appCtx);
                cachedIdentityJson = identity.toString();
                DeviceCapabilities.Report caps = DeviceCapabilities.inspect(appCtx);

                JSONObject statusData = null;
                String nativeErr = null;
                String policyText = null;
                if (NativeNode.isLoaded()) {
                    JSONObject statusEnv = new JSONObject(NativeNode.nativeStatus(dataDir));
                    if (statusEnv.optBoolean("ok", false)) {
                        statusData = statusEnv.optJSONObject("data");
                    } else {
                        nativeErr = statusEnv.optString("error", "状态读取失败");
                    }
                    if (reloadPolicy) {
                        JSONObject polEnv = new JSONObject(NativeNode.nativeReadPolicy(dataDir));
                        if (polEnv.optBoolean("ok", false)) {
                            JSONObject polData = polEnv.optJSONObject("data");
                            if (polData != null) {
                                policyText = polData.optString("policy", "");
                            }
                        }
                    }
                } else {
                    nativeErr = "原生库 libgamnode.so 未加载：" + NativeNode.getLoadError();
                }

                final JSONObject finalStatus = statusData;
                final String finalErr = nativeErr;
                final String finalPolicy = policyText;
                mainHandler.post(() -> renderSnapshot(identity, caps, finalStatus, finalErr, finalPolicy));
            } catch (Exception ex) {
                mainHandler.post(() -> showError("状态刷新异常：" + safeMessage(ex)));
            }
        });
    }

    private void renderSnapshot(
            JSONObject identity,
            DeviceCapabilities.Report caps,
            JSONObject status,
            String nativeErr,
            String policyText) {
        txtMachineId.setText(identity.optString("machineId", "—"));
        txtBuildFp.setText(identity.optString("buildFingerprint", "—"));
        txtWorkerSha.setText(identity.optString("workerSha256", "—"));

        boolean running = status != null && status.optBoolean("running", false);
        boolean paired = status != null && status.optBoolean("paired", false);
        String serverUrl = status != null ? status.optString("serverUrl", "") : "";
        String nodePublicId = status != null ? status.optString("nodePublicId", "") : "";
        String tunnelState = status != null ? status.optString("tunnelState", "stopped") : "stopped";
        String lastError = status != null ? status.optString("lastError", "") : "";
        int grants = status != null ? status.optInt("policyGrants", 0) : 0;

        nodeRunning = running;
        badgeRunState.setText(running ? R.string.status_running : R.string.status_stopped);
        badgeRunState.setBackgroundResource(running ? R.drawable.bg_banner_ok : R.drawable.bg_badge);
        badgeRunState.setTextColor(getColor(running ? R.color.ok_text : R.color.badge_text));

        btnToggleNode.setText(running ? R.string.btn_stop_node : R.string.btn_start_node);
        btnToggleNode.setBackgroundResource(running ? R.drawable.bg_button_danger : R.drawable.bg_button_primary);
        btnClearCreds.setEnabled(!running && paired);

        String model = identity.optString("model", "");
        String osVer = identity.optString("osVersion", "");
        int sdk = identity.optInt("sdkInt", 0);
        String arch = identity.optString("arch", "");
        String summary = "隧道状态：" + tunnelState
                + " · 设备：" + model + " (Android " + osVer + " / API " + sdk + " / " + arch + ")"
                + " · 策略授权：" + grants + " 条";
        txtStatusSummary.setText(summary);

        if (paired) {
            txtPairSummary.setText("已配对 · 服务端：" + serverUrl + " · 节点 ID：" + nodePublicId);
            if (inputServerUrl.getText().length() == 0 && !serverUrl.isEmpty()) {
                inputServerUrl.setText(serverUrl);
            }
        } else {
            txtPairSummary.setText(R.string.status_unpaired);
        }

        if (nativeErr != null && !nativeErr.isEmpty()) {
            showError(nativeErr);
        } else if (!lastError.isEmpty()) {
            showError("最近错误：" + lastError);
        }

        String a11yState = caps.accessibilityEnabled ? "已开启" : "未开启";
        String projState = caps.mediaProjectionActive ? "单次会话中" : "未授予（Android 11+ 默认使用无障碍截屏）";
        String shotState = caps.canScreenshot ? "可用" : "不可用（仅窗口与控件树）";
        StringBuilder perm = new StringBuilder();
        perm.append("无障碍服务：").append(a11yState).append('\n');
        perm.append("单次截屏（MediaProjection）：").append(projState).append('\n');
        perm.append("当前截屏能力：").append(shotState);
        txtPermSummary.setText(perm.toString());

        btnProjection.setText(caps.mediaProjectionActive ? R.string.btn_stop_projection : R.string.btn_grant_projection);

        boolean needNotif = Build.VERSION.SDK_INT >= 33
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED;
        btnRequestNotif.setVisibility(needNotif ? View.VISIBLE : View.GONE);

        String suText = suProbed ? (suAvailable ? "检测到 su（uid=0，未在独立 App 启用）" : "未检测到 su") : "未探测（点击上方按钮按需检查）";
        String priv = "Device Owner：" + (caps.isDeviceOwner ? "是" : "否")
                + " · Shizuku：" + (caps.shizukuInstalled ? "已安装" : "未安装")
                + " · su：" + suText;
        txtPrivilegeReport.setText(priv);

        bannerZeroGrants.setVisibility(grants == 0 ? View.VISIBLE : View.GONE);
        txtPolicyMeta.setText("mobile-policy.json（私有目录 0600，当前 " + grants + " 条授权，worker=" + DeviceIdentity.WORKER_VERSION + "）");
        if (policyText != null) {
            inputPolicy.setText(policyText);
        }
    }

    @Override
    @SuppressWarnings("deprecation")
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == REQ_MEDIA_PROJECTION) {
            if (resultCode != RESULT_OK || data == null) {
                showError("未授予单次截屏权限。");
                return;
            }
            int[] metrics = readDisplaySizeAndDpi();
            GamNodeService.startWithProjection(
                    getApplicationContext(),
                    resultCode,
                    data,
                    metrics[0],
                    metrics[1],
                    metrics[2]);
            showFeedback("已将单次截屏授权移交前台服务，不持久化保存。");
            mainHandler.postDelayed(() -> refreshState(false), 400);
        }
    }

    @Override
    public void onRequestPermissionsResult(int requestCode, String[] permissions, int[] grantResults) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults);
        if (requestCode == REQ_POST_NOTIFICATIONS) {
            refreshState(false);
        }
    }

    @SuppressWarnings("deprecation")
    private int[] readDisplaySizeAndDpi() {
        DisplayMetrics dm = getResources().getDisplayMetrics();
        int width = dm.widthPixels;
        int height = dm.heightPixels;
        int dpi = dm.densityDpi;
        if (Build.VERSION.SDK_INT >= 30) {
            WindowMetrics wm = getWindowManager().getCurrentWindowMetrics();
            Rect bounds = wm.getBounds();
            width = bounds.width();
            height = bounds.height();
        } else {
            DisplayMetrics real = new DisplayMetrics();
            getWindowManager().getDefaultDisplay().getRealMetrics(real);
            width = real.widthPixels;
            height = real.heightPixels;
            dpi = real.densityDpi;
        }
        return new int[]{Math.max(width, 1), Math.max(height, 1), Math.max(dpi, 120)};
    }

    private void copyText(String label, String text) {
        ClipboardManager cm = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
        if (cm != null) {
            cm.setPrimaryClip(ClipData.newPlainText(label, text));
            Toast.makeText(this, "已复制 " + label, Toast.LENGTH_SHORT).show();
        }
    }

    private void clearBanners() {
        bannerError.setVisibility(View.GONE);
        bannerFeedback.setVisibility(View.GONE);
    }

    private void showError(String message) {
        bannerFeedback.setVisibility(View.GONE);
        bannerError.setText(message);
        bannerError.setVisibility(View.VISIBLE);
    }

    private void showFeedback(String message) {
        bannerError.setVisibility(View.GONE);
        bannerFeedback.setText(message);
        bannerFeedback.setVisibility(View.VISIBLE);
    }

    private void postErrorAndEnable(String message, Button button) {
        mainHandler.post(() -> {
            button.setEnabled(true);
            showError(message);
        });
    }

    private static String safeMessage(Exception ex) {
        String msg = ex.getMessage();
        return (msg == null || msg.isEmpty()) ? ex.getClass().getSimpleName() : msg;
    }
}
