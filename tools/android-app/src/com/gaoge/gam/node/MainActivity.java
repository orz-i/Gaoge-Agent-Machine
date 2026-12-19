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
import android.app.AlertDialog;
import android.content.BroadcastReceiver;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.graphics.Rect;
import android.graphics.Typeface;
import android.media.projection.MediaProjectionManager;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.util.DisplayMetrics;
import android.view.View;
import android.view.WindowInsets;
import android.view.WindowMetrics;
import android.view.inputmethod.InputMethodManager;
import android.widget.Button;
import android.widget.EditText;
import android.widget.ImageView;
import android.widget.Switch;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * Operator UI for the standalone on-device GAM Android node.
 * Keeps everyday flows focused across three tabs (Home, Permissions, Settings)
 * and places pairing and developer internals in dedicated sub-pages.
 */
public final class MainActivity extends Activity {
    private static final int REQ_MEDIA_PROJECTION = 1001;
    private static final int REQ_POST_NOTIFICATIONS = 1002;
    private static final int REQ_PAIR_SCAN = 3001;
    private static final String PREFS_NAME = "gam_node_ui_prefs";
    private static final String PREF_SERVER_URL = "server_url";
    private static final String PREF_DEVICE_NAME = "device_name";
    private static final String PREF_ALLOW_HTTP = "allow_http";
    private static final String DENY_ALL_POLICY = "{\n  \"version\": 1,\n  \"devices\": []\n}\n";

    private static final int TAB_HOME = 0;
    private static final int TAB_PERMISSIONS = 1;
    private static final int TAB_SETTINGS = 2;

    private enum SubPage { NONE, PAIR, ADVANCED }
    private enum PolicyMode { DENY_ALL, READ_ONLY, CUSTOM }

    private final ExecutorService executor = Executors.newSingleThreadExecutor(r -> {
        Thread thread = new Thread(r, "gam-ui-worker");
        thread.setDaemon(true);
        return thread;
    });
    private final Handler mainHandler = new Handler(Looper.getMainLooper());

    // Navigation surfaces
    private View pageHome;
    private View pagePermissions;
    private View pageSettings;
    private View viewPair;
    private View viewAdvanced;
    private View tabHomePill;
    private View tabPermPill;
    private View tabSettingsPill;
    private ImageView tabHomeIcon;
    private ImageView tabPermIcon;
    private ImageView tabSettingsIcon;
    private TextView tabHomeLabel;
    private TextView tabPermLabel;
    private TextView tabSettingsLabel;

    // Home views
    private TextView pillHomeStatus;
    private TextView bannerHomeError;
    private TextView bannerHomeFeedback;
    private View heroIconBg;
    private ImageView heroIcon;
    private TextView heroTitle;
    private TextView heroSubtitle;
    private Button btnHeroAction;
    private TextView headingChecklist;
    private ImageView iconCheckServer;
    private ImageView iconCheckA11y;
    private ImageView iconCheckPolicy;
    private TextView valCheckServer;
    private TextView valCheckA11y;
    private TextView valCheckPolicy;
    private TextView txtHomeFooter;

    // Permissions views
    private TextView bannerPermError;
    private View cardModeDeny;
    private View cardModeReadOnly;
    private View cardModeCustom;
    private ImageView radioModeDeny;
    private ImageView radioModeReadOnly;
    private TextView txtModeCustomDesc;
    private TextView valPermA11y;
    private TextView descPermProj;
    private TextView valPermProj;
    private View divPermNotif;
    private View rowPermNotif;

    // Settings views
    private TextView bannerSettingsError;
    private TextView txtSettingsServer;
    private TextView txtSettingsDevice;
    private View rowSettingsClear;
    private TextView txtSettingsClear;
    private TextView subSettingsClear;
    private TextView txtSettingsAbout;

    // Pair sub-page views
    private TextView bannerPairError;
    private EditText inputServerUrl;
    private EditText inputPairToken;
    private TextView btnToggleMorePair;
    private View pairMoreContainer;
    private EditText inputDeviceName;
    private Switch switchAllowHttp;
    private Button btnPairSubmit;

    // Advanced sub-page views
    private TextView bannerAdvError;
    private TextView bannerAdvFeedback;
    private TextView txtMachineId;
    private TextView txtBuildFp;
    private TextView txtWorkerSha;
    private View divNodeId;
    private View rowCopyNodeId;
    private TextView txtNodeId;
    private TextView txtDeviceMeta;
    private TextView txtPolicyMeta;
    private EditText inputPolicy;
    private TextView txtPrivilegeReport;
    private Button btnProbePrivilege;

    private int activeTab = TAB_HOME;
    private SubPage activeSubPage = SubPage.NONE;
    private boolean morePairExpanded;
    private volatile boolean nodeRunning;
    private volatile boolean nodePaired;
    private volatile boolean suProbed;
    private volatile boolean suAvailable;
    private volatile String cachedIdentityJson = "";
    private PolicyMode activePolicyMode = PolicyMode.DENY_ALL;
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
        updateStaticLabels();
        selectTab(TAB_HOME);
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

    @Override
    @SuppressWarnings("deprecation")
    public void onBackPressed() {
        if (activeSubPage != SubPage.NONE) {
            closeSubPage();
            return;
        }
        if (activeTab != TAB_HOME) {
            selectTab(TAB_HOME);
            return;
        }
        super.onBackPressed();
    }

    @SuppressWarnings("deprecation")
    private void applySystemBarInsets() {
        View root = findViewById(R.id.root_container);
        View mainShell = findViewById(R.id.main_shell);
        View bottomNav = findViewById(R.id.bottom_nav);
        View pairView = findViewById(R.id.view_pair);
        View advView = findViewById(R.id.view_advanced);
        int baseNavBottom = bottomNav.getPaddingBottom();

        root.setOnApplyWindowInsetsListener((view, insets) -> {
            int top;
            int bottom;
            int imeBottom;
            int left;
            int right;
            if (Build.VERSION.SDK_INT >= 30) {
                android.graphics.Insets bars = insets.getInsets(WindowInsets.Type.systemBars());
                android.graphics.Insets ime = insets.getInsets(WindowInsets.Type.ime());
                top = bars.top;
                bottom = bars.bottom;
                imeBottom = Math.max(bars.bottom, ime.bottom);
                left = bars.left;
                right = bars.right;
            } else {
                top = insets.getSystemWindowInsetTop();
                bottom = insets.getSystemWindowInsetBottom();
                imeBottom = bottom;
                left = insets.getSystemWindowInsetLeft();
                right = insets.getSystemWindowInsetRight();
            }
            mainShell.setPadding(left, top, right, 0);
            bottomNav.setPadding(0, bottomNav.getPaddingTop(), 0, baseNavBottom + bottom);
            pairView.setPadding(left, top, right, imeBottom);
            advView.setPadding(left, top, right, imeBottom);
            return insets;
        });
    }

    private void bindViews() {
        pageHome = findViewById(R.id.page_home);
        pagePermissions = findViewById(R.id.page_permissions);
        pageSettings = findViewById(R.id.page_settings);
        viewPair = findViewById(R.id.view_pair);
        viewAdvanced = findViewById(R.id.view_advanced);
        tabHomePill = findViewById(R.id.tab_home_pill);
        tabPermPill = findViewById(R.id.tab_perm_pill);
        tabSettingsPill = findViewById(R.id.tab_settings_pill);
        tabHomeIcon = findViewById(R.id.tab_home_icon);
        tabPermIcon = findViewById(R.id.tab_perm_icon);
        tabSettingsIcon = findViewById(R.id.tab_settings_icon);
        tabHomeLabel = findViewById(R.id.tab_home_label);
        tabPermLabel = findViewById(R.id.tab_perm_label);
        tabSettingsLabel = findViewById(R.id.tab_settings_label);

        pillHomeStatus = findViewById(R.id.pill_home_status);
        bannerHomeError = findViewById(R.id.banner_home_error);
        bannerHomeFeedback = findViewById(R.id.banner_home_feedback);
        heroIconBg = findViewById(R.id.hero_icon_bg);
        heroIcon = findViewById(R.id.hero_icon);
        heroTitle = findViewById(R.id.hero_title);
        heroSubtitle = findViewById(R.id.hero_subtitle);
        btnHeroAction = findViewById(R.id.btn_hero_action);
        headingChecklist = findViewById(R.id.heading_checklist);
        iconCheckServer = findViewById(R.id.icon_check_server);
        iconCheckA11y = findViewById(R.id.icon_check_a11y);
        iconCheckPolicy = findViewById(R.id.icon_check_policy);
        valCheckServer = findViewById(R.id.val_check_server);
        valCheckA11y = findViewById(R.id.val_check_a11y);
        valCheckPolicy = findViewById(R.id.val_check_policy);
        txtHomeFooter = findViewById(R.id.txt_home_footer);

        bannerPermError = findViewById(R.id.banner_perm_error);
        cardModeDeny = findViewById(R.id.card_mode_deny);
        cardModeReadOnly = findViewById(R.id.card_mode_readonly);
        cardModeCustom = findViewById(R.id.card_mode_custom);
        radioModeDeny = findViewById(R.id.radio_mode_deny);
        radioModeReadOnly = findViewById(R.id.radio_mode_readonly);
        txtModeCustomDesc = findViewById(R.id.txt_mode_custom_desc);
        valPermA11y = findViewById(R.id.val_perm_a11y);
        descPermProj = findViewById(R.id.desc_perm_proj);
        valPermProj = findViewById(R.id.val_perm_proj);
        divPermNotif = findViewById(R.id.div_perm_notif);
        rowPermNotif = findViewById(R.id.row_perm_notif);

        bannerSettingsError = findViewById(R.id.banner_settings_error);
        txtSettingsServer = findViewById(R.id.txt_settings_server);
        txtSettingsDevice = findViewById(R.id.txt_settings_device);
        rowSettingsClear = findViewById(R.id.row_settings_clear);
        txtSettingsClear = findViewById(R.id.txt_settings_clear);
        subSettingsClear = findViewById(R.id.sub_settings_clear);
        txtSettingsAbout = findViewById(R.id.txt_settings_about);

        bannerPairError = findViewById(R.id.banner_pair_error);
        inputServerUrl = findViewById(R.id.input_server_url);
        inputPairToken = findViewById(R.id.input_pair_token);
        btnToggleMorePair = findViewById(R.id.btn_toggle_more_pair);
        pairMoreContainer = findViewById(R.id.pair_more_container);
        inputDeviceName = findViewById(R.id.input_device_name);
        switchAllowHttp = findViewById(R.id.switch_allow_http);
        btnPairSubmit = findViewById(R.id.btn_pair_submit);

        bannerAdvError = findViewById(R.id.banner_adv_error);
        bannerAdvFeedback = findViewById(R.id.banner_adv_feedback);
        txtMachineId = findViewById(R.id.txt_machine_id);
        txtBuildFp = findViewById(R.id.txt_build_fp);
        txtWorkerSha = findViewById(R.id.txt_worker_sha);
        divNodeId = findViewById(R.id.div_node_id);
        rowCopyNodeId = findViewById(R.id.row_copy_node_id);
        txtNodeId = findViewById(R.id.txt_node_id);
        txtDeviceMeta = findViewById(R.id.txt_device_meta);
        txtPolicyMeta = findViewById(R.id.txt_policy_meta);
        inputPolicy = findViewById(R.id.input_policy);
        txtPrivilegeReport = findViewById(R.id.txt_privilege_report);
        btnProbePrivilege = findViewById(R.id.btn_probe_privilege);
    }

    private void updateStaticLabels() {
        descPermProj.setText(Build.VERSION.SDK_INT >= 30
                ? R.string.perm_proj_desc_optional
                : R.string.perm_proj_desc_required);
        String version = "0.4.0";
        try {
            PackageInfo info = getPackageManager().getPackageInfo(getPackageName(), 0);
            if (info != null && info.versionName != null && !info.versionName.isEmpty()) {
                version = info.versionName;
            }
        } catch (Exception ignored) {
            // Fall back to default version label.
        }
        txtSettingsAbout.setText(getString(R.string.settings_about_fmt, version));
    }

    private void restoreNonSensitivePrefs() {
        SharedPreferences prefs = getSharedPreferences(PREFS_NAME, MODE_PRIVATE);
        inputServerUrl.setText(prefs.getString(PREF_SERVER_URL, ""));
        String defaultName = Build.MODEL != null && !Build.MODEL.isEmpty() ? Build.MODEL : "Android";
        inputDeviceName.setText(prefs.getString(PREF_DEVICE_NAME, defaultName));
        boolean allowHttp = prefs.getBoolean(PREF_ALLOW_HTTP, false);
        switchAllowHttp.setChecked(allowHttp);
        if (allowHttp) {
            morePairExpanded = true;
            pairMoreContainer.setVisibility(View.VISIBLE);
            btnToggleMorePair.setText(R.string.toggle_more_options_hide);
        }
    }

    private void saveNonSensitivePrefs(String serverUrl, String deviceName, boolean allowHttp) {
        getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit()
                .putString(PREF_SERVER_URL, serverUrl)
                .putString(PREF_DEVICE_NAME, deviceName)
                .putBoolean(PREF_ALLOW_HTTP, allowHttp)
                .apply();
    }

    private void bindActions() {
        findViewById(R.id.tab_home).setOnClickListener(v -> selectTab(TAB_HOME));
        findViewById(R.id.tab_permissions).setOnClickListener(v -> selectTab(TAB_PERMISSIONS));
        findViewById(R.id.tab_settings).setOnClickListener(v -> selectTab(TAB_SETTINGS));

        btnHeroAction.setOnClickListener(v -> {
            if (!nodePaired && !nodeRunning) {
                openSubPage(SubPage.PAIR);
                return;
            }
            handleToggleNode();
        });
        findViewById(R.id.row_check_server).setOnClickListener(v -> {
            if (nodePaired) {
                selectTab(TAB_SETTINGS);
            } else {
                openSubPage(SubPage.PAIR);
            }
        });
        findViewById(R.id.row_check_a11y).setOnClickListener(v -> selectTab(TAB_PERMISSIONS));
        findViewById(R.id.row_check_policy).setOnClickListener(v -> selectTab(TAB_PERMISSIONS));

        cardModeDeny.setOnClickListener(v -> applyDenyAllMode());
        cardModeReadOnly.setOnClickListener(v -> applyReadOnlyMode());
        cardModeCustom.setOnClickListener(v -> openSubPage(SubPage.ADVANCED));
        findViewById(R.id.row_perm_a11y).setOnClickListener(v -> openAccessibilitySettings());
        findViewById(R.id.row_perm_proj).setOnClickListener(v -> handleProjectionToggle());
        rowPermNotif.setOnClickListener(v -> requestNotificationPermission());
        findViewById(R.id.link_a11y_help).setOnClickListener(v -> showRestrictedSettingsHelp());

        findViewById(R.id.row_settings_repair).setOnClickListener(v -> openSubPage(SubPage.PAIR));
        rowSettingsClear.setOnClickListener(v -> confirmClearCredentials());
        findViewById(R.id.row_settings_advanced).setOnClickListener(v -> openSubPage(SubPage.ADVANCED));

        findViewById(R.id.btn_pair_back).setOnClickListener(v -> closeSubPage());
        findViewById(R.id.btn_pair_scan).setOnClickListener(v -> {
            Intent intent = new Intent(this, QrScanActivity.class);
            startActivityForResult(intent, REQ_PAIR_SCAN);
        });
        btnToggleMorePair.setOnClickListener(v -> toggleMorePairOptions());
        btnPairSubmit.setOnClickListener(v -> handlePair());

        findViewById(R.id.btn_adv_back).setOnClickListener(v -> closeSubPage());
        findViewById(R.id.row_copy_machine_id).setOnClickListener(v ->
                copyText("Machine ID", txtMachineId.getText().toString()));
        findViewById(R.id.row_copy_build_fp).setOnClickListener(v ->
                copyText("Build Fingerprint", txtBuildFp.getText().toString()));
        findViewById(R.id.row_copy_worker_sha).setOnClickListener(v ->
                copyText("Worker SHA-256", txtWorkerSha.getText().toString()));
        rowCopyNodeId.setOnClickListener(v ->
                copyText("节点 ID", txtNodeId.getText().toString()));
        findViewById(R.id.btn_fill_template).setOnClickListener(v -> loadPolicyTemplate(false));
        findViewById(R.id.btn_copy_template).setOnClickListener(v -> loadPolicyTemplate(true));
        findViewById(R.id.btn_reload_policy).setOnClickListener(v -> {
            hideBanner(bannerAdvError);
            hideBanner(bannerAdvFeedback);
            refreshState(true);
            Toast.makeText(this, "已重新读取策略", Toast.LENGTH_SHORT).show();
        });
        findViewById(R.id.btn_save_policy).setOnClickListener(v -> handleSavePolicy());
        btnProbePrivilege.setOnClickListener(v -> handleProbePrivilege());
    }

    private void selectTab(int tab) {
        activeTab = tab;
        pageHome.setVisibility(tab == TAB_HOME ? View.VISIBLE : View.GONE);
        pagePermissions.setVisibility(tab == TAB_PERMISSIONS ? View.VISIBLE : View.GONE);
        pageSettings.setVisibility(tab == TAB_SETTINGS ? View.VISIBLE : View.GONE);

        styleTab(tabHomePill, tabHomeIcon, tabHomeLabel, tab == TAB_HOME);
        styleTab(tabPermPill, tabPermIcon, tabPermLabel, tab == TAB_PERMISSIONS);
        styleTab(tabSettingsPill, tabSettingsIcon, tabSettingsLabel, tab == TAB_SETTINGS);
        hideBanner(bannerHomeFeedback);
    }

    private void styleTab(View pill, ImageView icon, TextView label, boolean selected) {
        int color = getColor(selected ? R.color.accent : R.color.text_muted);
        pill.setBackgroundResource(selected ? R.drawable.bg_nav_pill : 0);
        icon.setColorFilter(color);
        label.setTextColor(color);
        label.setTypeface(Typeface.create(selected ? "sans-serif-medium" : "sans-serif", Typeface.NORMAL));
    }

    private void openSubPage(SubPage page) {
        activeSubPage = page;
        viewPair.setVisibility(page == SubPage.PAIR ? View.VISIBLE : View.GONE);
        viewAdvanced.setVisibility(page == SubPage.ADVANCED ? View.VISIBLE : View.GONE);
        if (page == SubPage.PAIR) {
            hideBanner(bannerPairError);
        } else if (page == SubPage.ADVANCED) {
            hideBanner(bannerAdvError);
            hideBanner(bannerAdvFeedback);
            refreshState(true);
        }
    }

    private void closeSubPage() {
        hideKeyboard();
        inputPairToken.setText("");
        activeSubPage = SubPage.NONE;
        viewPair.setVisibility(View.GONE);
        viewAdvanced.setVisibility(View.GONE);
    }

    private void toggleMorePairOptions() {
        morePairExpanded = !morePairExpanded;
        pairMoreContainer.setVisibility(morePairExpanded ? View.VISIBLE : View.GONE);
        btnToggleMorePair.setText(morePairExpanded
                ? R.string.toggle_more_options_hide
                : R.string.toggle_more_options_show);
    }

    private void handlePair() {
        hideBanner(bannerPairError);
        String serverUrl = inputServerUrl.getText().toString().trim();
        String pairToken = inputPairToken.getText().toString().trim();
        String deviceName = inputDeviceName.getText().toString().trim();
        boolean allowHttp = switchAllowHttp.isChecked();
        inputPairToken.setText("");
        hideKeyboard();

        if (serverUrl.isEmpty() || pairToken.isEmpty()) {
            showBanner(bannerPairError, "请填写服务端地址和配对令牌。");
            return;
        }
        if (!NativeNode.isLoaded()) {
            showBanner(bannerPairError, "原生组件未加载：" + NativeNode.getLoadError());
            return;
        }
        saveNonSensitivePrefs(serverUrl, deviceName, allowHttp);
        btnPairSubmit.setEnabled(false);
        btnPairSubmit.setText(R.string.btn_pairing);
        executor.execute(() -> {
            try {
                String dataDir = DeviceIdentity.dataDir(getApplicationContext());
                String identityJson = DeviceIdentity.buildIdentityJson(getApplicationContext()).toString();
                String raw = NativeNode.nativePair(dataDir, serverUrl, pairToken, deviceName, allowHttp, identityJson);
                JSONObject env = new JSONObject(raw);
                boolean ok = env.optBoolean("ok", false);
                String err = env.optString("error", "配对失败");
                mainHandler.post(() -> {
                    btnPairSubmit.setEnabled(true);
                    btnPairSubmit.setText(R.string.btn_pair_submit);
                    if (ok) {
                        closeSubPage();
                        selectTab(TAB_HOME);
                        hideBanner(bannerHomeError);
                        showBanner(bannerHomeFeedback, "服务端配对成功。");
                        refreshState(false);
                    } else {
                        showBanner(bannerPairError, err);
                    }
                });
            } catch (Exception ex) {
                mainHandler.post(() -> {
                    btnPairSubmit.setEnabled(true);
                    btnPairSubmit.setText(R.string.btn_pair_submit);
                    showBanner(bannerPairError, "配对失败：" + safeMessage(ex));
                });
            }
        });
    }

    private void confirmClearCredentials() {
        hideBanner(bannerSettingsError);
        if (!nodePaired) {
            return;
        }
        if (nodeRunning) {
            Toast.makeText(this, R.string.settings_clear_creds_running, Toast.LENGTH_SHORT).show();
            return;
        }
        new AlertDialog.Builder(this)
                .setTitle(R.string.dialog_clear_title)
                .setMessage(R.string.dialog_clear_body)
                .setNegativeButton(R.string.dialog_cancel, null)
                .setPositiveButton(R.string.dialog_confirm_clear, (d, which) -> handleClearCredentials())
                .show();
    }

    private void handleClearCredentials() {
        if (!NativeNode.isLoaded()) {
            showBanner(bannerSettingsError, "原生组件未加载：" + NativeNode.getLoadError());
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
                        Toast.makeText(this, "已清除本地连接凭据", Toast.LENGTH_SHORT).show();
                        refreshState(false);
                    } else {
                        showBanner(bannerSettingsError, err);
                    }
                });
            } catch (Exception ex) {
                mainHandler.post(() -> showBanner(bannerSettingsError, "清除失败：" + safeMessage(ex)));
            }
        });
    }

    private void handleToggleNode() {
        hideBanner(bannerHomeError);
        hideBanner(bannerHomeFeedback);
        if (nodeRunning) {
            GamNodeService.stopNode(getApplicationContext());
            showBanner(bannerHomeFeedback, "正在停止节点…");
            mainHandler.postDelayed(() -> refreshState(false), 350);
            return;
        }
        if (!NativeNode.isLoaded()) {
            showBanner(bannerHomeError, "原生组件未加载：" + NativeNode.getLoadError());
            return;
        }
        boolean allowHttp = switchAllowHttp.isChecked();
        saveNonSensitivePrefs(
                inputServerUrl.getText().toString().trim(),
                inputDeviceName.getText().toString().trim(),
                allowHttp);
        GamNodeService.startNode(getApplicationContext(), allowHttp);
        mainHandler.postDelayed(() -> refreshState(false), 450);
    }

    private void applyDenyAllMode() {
        hideBanner(bannerPermError);
        if (activePolicyMode == PolicyMode.DENY_ALL) {
            return;
        }
        if (!NativeNode.isLoaded()) {
            showBanner(bannerPermError, "原生组件未加载：" + NativeNode.getLoadError());
            return;
        }
        setModeCardsEnabled(false);
        executor.execute(() -> {
            try {
                String dataDir = DeviceIdentity.dataDir(getApplicationContext());
                JSONObject env = new JSONObject(NativeNode.nativeSavePolicy(dataDir, DENY_ALL_POLICY));
                boolean ok = env.optBoolean("ok", false);
                String err = env.optString("error", "切换失败");
                mainHandler.post(() -> {
                    setModeCardsEnabled(true);
                    if (ok) {
                        Toast.makeText(this, "已切换为“全部禁止”", Toast.LENGTH_SHORT).show();
                        refreshState(true);
                    } else {
                        showBanner(bannerPermError, err);
                    }
                });
            } catch (Exception ex) {
                mainHandler.post(() -> {
                    setModeCardsEnabled(true);
                    showBanner(bannerPermError, "切换失败：" + safeMessage(ex));
                });
            }
        });
    }

    private void applyReadOnlyMode() {
        hideBanner(bannerPermError);
        if (activePolicyMode == PolicyMode.READ_ONLY) {
            return;
        }
        if (!NativeNode.isLoaded()) {
            showBanner(bannerPermError, "原生组件未加载：" + NativeNode.getLoadError());
            return;
        }
        setModeCardsEnabled(false);
        executor.execute(() -> {
            try {
                Context appCtx = getApplicationContext();
                String dataDir = DeviceIdentity.dataDir(appCtx);
                String identityJson = cachedIdentityJson;
                if (identityJson.isEmpty()) {
                    identityJson = DeviceIdentity.buildIdentityJson(appCtx).toString();
                    cachedIdentityJson = identityJson;
                }
                JSONObject tmplEnv = new JSONObject(NativeNode.nativePolicyTemplate(identityJson));
                if (!tmplEnv.optBoolean("ok", false)) {
                    String err = tmplEnv.optString("error", "生成只读权限失败");
                    mainHandler.post(() -> {
                        setModeCardsEnabled(true);
                        showBanner(bannerPermError, err);
                    });
                    return;
                }
                JSONObject tmplData = tmplEnv.optJSONObject("data");
                String policy = tmplData != null ? tmplData.optString("policy", "") : "";
                JSONObject saveEnv = new JSONObject(NativeNode.nativeSavePolicy(dataDir, policy));
                boolean ok = saveEnv.optBoolean("ok", false);
                String err = saveEnv.optString("error", "保存权限失败");
                mainHandler.post(() -> {
                    setModeCardsEnabled(true);
                    if (ok) {
                        Toast.makeText(this, "已切换为“仅查看”", Toast.LENGTH_SHORT).show();
                        refreshState(true);
                    } else {
                        showBanner(bannerPermError, err);
                    }
                });
            } catch (Exception ex) {
                mainHandler.post(() -> {
                    setModeCardsEnabled(true);
                    showBanner(bannerPermError, "切换失败：" + safeMessage(ex));
                });
            }
        });
    }

    private void setModeCardsEnabled(boolean enabled) {
        cardModeDeny.setEnabled(enabled);
        cardModeReadOnly.setEnabled(enabled);
    }

    private void openAccessibilitySettings() {
        try {
            Intent intent = new Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS);
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
            startActivity(intent);
        } catch (Exception ex) {
            showBanner(bannerPermError, "无法打开系统无障碍设置：" + safeMessage(ex));
        }
    }

    private void showRestrictedSettingsHelp() {
        new AlertDialog.Builder(this)
                .setTitle(R.string.perm_a11y_help_title)
                .setMessage(R.string.perm_a11y_help_body)
                .setPositiveButton(R.string.dialog_ok, null)
                .show();
    }

    @SuppressWarnings("deprecation")
    private void handleProjectionToggle() {
        hideBanner(bannerPermError);
        if (ScreenCaptureManager.isActive()) {
            ScreenCaptureManager.stop();
            Toast.makeText(this, "已停止单次屏幕共享", Toast.LENGTH_SHORT).show();
            refreshState(false);
            return;
        }
        MediaProjectionManager mgr = (MediaProjectionManager) getSystemService(Context.MEDIA_PROJECTION_SERVICE);
        if (mgr == null) {
            showBanner(bannerPermError, "当前设备不支持屏幕共享。");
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
        hideBanner(bannerAdvError);
        btnProbePrivilege.setEnabled(false);
        txtPrivilegeReport.setText("正在按需探测运行环境…");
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
        hideBanner(bannerAdvError);
        hideBanner(bannerAdvFeedback);
        if (!NativeNode.isLoaded()) {
            showBanner(bannerAdvError, "原生组件未加载：" + NativeNode.getLoadError());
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
                        showBanner(bannerAdvError, err);
                        return;
                    }
                    inputPolicy.setText(policy);
                    if (copyToClipboard) {
                        copyText("只读策略模板", policy);
                    } else {
                        showBanner(bannerAdvFeedback, "已填入只读策略模板，核对后点击“校验并保存”。");
                    }
                });
            } catch (Exception ex) {
                mainHandler.post(() -> showBanner(bannerAdvError, "生成模板异常：" + safeMessage(ex)));
            }
        });
    }

    private void handleSavePolicy() {
        hideBanner(bannerAdvError);
        hideBanner(bannerAdvFeedback);
        hideKeyboard();
        if (!NativeNode.isLoaded()) {
            showBanner(bannerAdvError, "原生组件未加载：" + NativeNode.getLoadError());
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
                        showBanner(bannerAdvFeedback, "策略校验通过并已保存，共 " + grants + " 条规则。");
                        refreshState(true);
                    } else {
                        showBanner(bannerAdvError, "策略校验失败（原有策略未改动）：" + err);
                    }
                });
            } catch (Exception ex) {
                mainHandler.post(() -> showBanner(bannerAdvError, "保存策略异常：" + safeMessage(ex)));
            }
        });
    }

    private void refreshState(boolean reloadEditor) {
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
                    JSONObject polEnv = new JSONObject(NativeNode.nativeReadPolicy(dataDir));
                    if (polEnv.optBoolean("ok", false)) {
                        JSONObject polData = polEnv.optJSONObject("data");
                        if (polData != null) {
                            policyText = polData.optString("policy", "");
                        }
                    }
                } else {
                    nativeErr = "原生库 libgamnode.so 未加载：" + NativeNode.getLoadError();
                }

                final JSONObject finalStatus = statusData;
                final String finalErr = nativeErr;
                final String finalPolicy = policyText;
                mainHandler.post(() -> renderSnapshot(identity, caps, finalStatus, finalErr, finalPolicy, reloadEditor));
            } catch (Exception ex) {
                mainHandler.post(() -> showBanner(bannerHomeError, "状态刷新异常：" + safeMessage(ex)));
            }
        });
    }

    private void renderSnapshot(
            JSONObject identity,
            DeviceCapabilities.Report caps,
            JSONObject status,
            String nativeErr,
            String policyText,
            boolean reloadEditor) {
        boolean running = status != null && status.optBoolean("running", false);
        boolean paired = status != null && status.optBoolean("paired", false);
        String serverUrl = status != null ? status.optString("serverUrl", "") : "";
        String nodePublicId = status != null ? status.optString("nodePublicId", "") : "";
        String tunnelState = status != null ? status.optString("tunnelState", "stopped") : "stopped";
        String lastError = status != null ? status.optString("lastError", "") : "";
        int grants = status != null ? status.optInt("policyGrants", 0) : 0;

        nodeRunning = running;
        nodePaired = paired;
        activePolicyMode = detectPolicyMode(policyText, grants, identity.optString("machineId", ""));

        if (paired && inputServerUrl.getText().length() == 0 && !serverUrl.isEmpty()) {
            inputServerUrl.setText(serverUrl);
        }

        renderHome(running, paired, tunnelState, serverUrl, caps.accessibilityEnabled, grants, nativeErr, lastError);
        renderPermissions(caps, grants);
        renderSettings(running, paired, serverUrl);
        renderAdvanced(identity, caps, paired, nodePublicId, grants, policyText, reloadEditor);
    }

    private void renderHome(
            boolean running,
            boolean paired,
            String tunnelState,
            String serverUrl,
            boolean a11yReady,
            int grants,
            String nativeErr,
            String lastError) {
        if (nativeErr != null && !nativeErr.isEmpty()) {
            showBanner(bannerHomeError, nativeErr);
        } else if (!lastError.isEmpty() && running) {
            showBanner(bannerHomeError, "连接提示：" + lastError);
        } else if (!lastError.isEmpty() && !running && paired) {
            showBanner(bannerHomeError, lastError);
        } else {
            hideBanner(bannerHomeError);
        }

        boolean connected = running && "connected".equalsIgnoreCase(tunnelState);
        boolean reconnecting = running && ("reconnecting".equalsIgnoreCase(tunnelState)
                || "disconnected".equalsIgnoreCase(tunnelState));
        boolean readyToStart = paired && a11yReady && grants > 0;

        if (running) {
            hideBanner(bannerHomeFeedback);
            btnHeroAction.setText(R.string.btn_stop_node);
            btnHeroAction.setBackgroundResource(R.drawable.bg_button_danger);
            heroIcon.setImageResource(R.drawable.ic_power);
            if (connected) {
                setPill(R.string.pill_running, R.drawable.bg_pill_ok, R.color.ok_text);
                heroIconBg.setBackgroundResource(R.drawable.bg_hero_ok);
                heroIcon.setColorFilter(getColor(R.color.ok_text));
                heroTitle.setText(R.string.hero_title_running);
                if (!a11yReady) {
                    heroSubtitle.setText(R.string.hero_sub_running_no_a11y);
                } else if (grants > 0) {
                    heroSubtitle.setText(R.string.hero_sub_running_active);
                } else {
                    heroSubtitle.setText(R.string.hero_sub_running_deny);
                }
            } else {
                setPill(R.string.pill_connecting, R.drawable.bg_tag_accent, R.color.accent);
                heroIconBg.setBackgroundResource(R.drawable.bg_hero_accent);
                heroIcon.setColorFilter(getColor(R.color.accent));
                heroTitle.setText(reconnecting
                        ? R.string.hero_title_reconnecting
                        : R.string.hero_title_connecting);
                heroSubtitle.setText(reconnecting
                        ? R.string.hero_sub_reconnecting
                        : R.string.hero_sub_connecting);
            }
        } else if (!paired) {
            setPill(R.string.pill_unpaired, R.drawable.bg_badge, R.color.badge_text);
            heroIconBg.setBackgroundResource(R.drawable.bg_hero_idle);
            heroIcon.setImageResource(R.drawable.ic_link);
            heroIcon.setColorFilter(getColor(R.color.text_secondary));
            heroTitle.setText(R.string.hero_title_unpaired);
            heroSubtitle.setText(R.string.hero_sub_unpaired);
            btnHeroAction.setText(R.string.btn_connect_server);
            btnHeroAction.setBackgroundResource(R.drawable.bg_button_primary);
        } else {
            setPill(R.string.pill_stopped, R.drawable.bg_badge, R.color.badge_text);
            heroIconBg.setBackgroundResource(readyToStart ? R.drawable.bg_hero_accent : R.drawable.bg_hero_idle);
            heroIcon.setImageResource(R.drawable.ic_power);
            heroIcon.setColorFilter(getColor(readyToStart ? R.color.accent : R.color.text_secondary));
            heroTitle.setText(R.string.hero_title_stopped);
            heroSubtitle.setText(readyToStart
                    ? R.string.hero_sub_stopped_ready
                    : R.string.hero_sub_stopped_setup);
            btnHeroAction.setText(R.string.btn_start_node);
            btnHeroAction.setBackgroundResource(R.drawable.bg_button_primary);
        }

        headingChecklist.setText(readyToStart ? R.string.section_checklist_ready : R.string.section_checklist);
        setChecklistRow(iconCheckServer, valCheckServer, paired,
                connected ? R.string.state_connected : (paired ? R.string.state_paired : R.string.state_unpaired));
        setChecklistRow(iconCheckA11y, valCheckA11y, a11yReady,
                a11yReady ? R.string.state_on : R.string.state_off);
        int policyLabel = activePolicyMode == PolicyMode.READ_ONLY
                ? R.string.state_read_only
                : (activePolicyMode == PolicyMode.CUSTOM ? R.string.state_custom : R.string.state_deny_all);
        setChecklistRow(iconCheckPolicy, valCheckPolicy, grants > 0, policyLabel);

        if (paired && !serverUrl.isEmpty()) {
            txtHomeFooter.setText("服务端：" + formatServerHost(serverUrl));
            txtHomeFooter.setVisibility(View.VISIBLE);
        } else {
            txtHomeFooter.setVisibility(View.GONE);
        }
    }

    private void setPill(int textRes, int bgRes, int colorRes) {
        pillHomeStatus.setText(textRes);
        pillHomeStatus.setBackgroundResource(bgRes);
        pillHomeStatus.setTextColor(getColor(colorRes));
    }

    private void setChecklistRow(ImageView icon, TextView value, boolean done, int textRes) {
        icon.setImageResource(done ? R.drawable.ic_check_circle : R.drawable.ic_dot_warn);
        value.setText(textRes);
        value.setTextColor(getColor(done ? R.color.ok_text : R.color.text_muted));
    }

    private void renderPermissions(DeviceCapabilities.Report caps, int grants) {
        boolean isDeny = activePolicyMode == PolicyMode.DENY_ALL;
        boolean isReadOnly = activePolicyMode == PolicyMode.READ_ONLY;
        boolean isCustom = activePolicyMode == PolicyMode.CUSTOM;

        cardModeDeny.setBackgroundResource(isDeny ? R.drawable.bg_choice_selected : R.drawable.bg_choice_idle);
        radioModeDeny.setImageResource(isDeny ? R.drawable.ic_radio_on : R.drawable.ic_radio_off);
        cardModeReadOnly.setBackgroundResource(isReadOnly ? R.drawable.bg_choice_selected : R.drawable.bg_choice_idle);
        radioModeReadOnly.setImageResource(isReadOnly ? R.drawable.ic_radio_on : R.drawable.ic_radio_off);
        cardModeCustom.setVisibility(isCustom ? View.VISIBLE : View.GONE);
        if (isCustom) {
            txtModeCustomDesc.setText(getString(R.string.mode_custom_desc_fmt, grants));
        }

        if (caps.accessibilityEnabled) {
            valPermA11y.setText(R.string.state_on);
            valPermA11y.setTextColor(getColor(R.color.ok_text));
        } else {
            valPermA11y.setText(R.string.state_go_enable);
            valPermA11y.setTextColor(getColor(R.color.accent));
        }

        if (caps.mediaProjectionActive) {
            valPermProj.setText(R.string.state_active);
            valPermProj.setTextColor(getColor(R.color.ok_text));
        } else {
            valPermProj.setText(R.string.state_off);
            valPermProj.setTextColor(getColor(R.color.text_muted));
        }

        boolean needNotif = Build.VERSION.SDK_INT >= 33
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED;
        divPermNotif.setVisibility(needNotif ? View.VISIBLE : View.GONE);
        rowPermNotif.setVisibility(needNotif ? View.VISIBLE : View.GONE);
    }

    private void renderSettings(boolean running, boolean paired, String serverUrl) {
        if (paired && !serverUrl.isEmpty()) {
            txtSettingsServer.setText(formatServerHost(serverUrl));
        } else {
            txtSettingsServer.setText(R.string.state_unpaired);
        }
        String devName = inputDeviceName.getText().toString().trim();
        if (devName.isEmpty()) {
            devName = Build.MODEL != null && !Build.MODEL.isEmpty() ? Build.MODEL : "Android";
        }
        txtSettingsDevice.setText("设备名称：" + devName);

        boolean canClear = paired && !running;
        rowSettingsClear.setEnabled(paired);
        txtSettingsClear.setTextColor(getColor(canClear ? R.color.danger_text : R.color.text_muted));
        subSettingsClear.setVisibility(paired && running ? View.VISIBLE : View.GONE);
    }

    private void renderAdvanced(
            JSONObject identity,
            DeviceCapabilities.Report caps,
            boolean paired,
            String nodePublicId,
            int grants,
            String policyText,
            boolean reloadEditor) {
        txtMachineId.setText(identity.optString("machineId", "—"));
        txtBuildFp.setText(identity.optString("buildFingerprint", "—"));
        txtWorkerSha.setText(identity.optString("workerSha256", "—"));

        boolean showNodeId = paired && !nodePublicId.isEmpty();
        divNodeId.setVisibility(showNodeId ? View.VISIBLE : View.GONE);
        rowCopyNodeId.setVisibility(showNodeId ? View.VISIBLE : View.GONE);
        if (showNodeId) {
            txtNodeId.setText(nodePublicId);
        }

        String meta = identity.optString("model", "—")
                + " · Android " + identity.optString("osVersion", "?")
                + " (API " + identity.optInt("sdkInt", 0) + ")"
                + " · " + identity.optString("arch", "?")
                + " · worker=" + DeviceIdentity.WORKER_VERSION;
        txtDeviceMeta.setText(meta);

        txtPolicyMeta.setText("mobile-policy.json · 0600 · 当前 " + grants + " 条规则");
        if (reloadEditor && policyText != null) {
            inputPolicy.setText(policyText);
        }

        String suText = suProbed
                ? (suAvailable ? "检测到 su（uid=0，未在独立 App 启用）" : "未检测到 su")
                : "未探测（点击下方按钮按需检查）";
        String report = "Device Owner：" + (caps.isDeviceOwner ? "是" : "否")
                + "\nShizuku：" + (caps.shizukuInstalled ? "已安装" : "未安装")
                + "\nsu：" + suText;
        txtPrivilegeReport.setText(report);
    }

    private static PolicyMode detectPolicyMode(String policyText, int grants, String machineId) {
        if (grants <= 0) {
            return PolicyMode.DENY_ALL;
        }
        if (grants != 1 || policyText == null || policyText.isEmpty()) {
            return PolicyMode.CUSTOM;
        }
        try {
            JSONObject doc = new JSONObject(policyText);
            JSONArray devices = doc.optJSONArray("devices");
            if (devices == null || devices.length() != 1) {
                return PolicyMode.CUSTOM;
            }
            JSONObject grant = devices.optJSONObject(0);
            if (grant == null) {
                return PolicyMode.CUSTOM;
            }
            if (!machineId.isEmpty() && !machineId.equals(grant.optString("machineId", ""))) {
                return PolicyMode.CUSTOM;
            }
            JSONObject accepted = grant.optJSONObject("accepted");
            if (accepted == null) {
                return PolicyMode.CUSTOM;
            }
            JSONArray actions = accepted.optJSONArray("actions");
            boolean noActions = actions == null || actions.length() == 0;
            if ("read_only".equals(accepted.optString("inputPolicy", ""))
                    && "interactive".equals(accepted.optString("target", ""))
                    && "app_sandbox".equals(accepted.optString("privilegeTier", ""))
                    && noActions) {
                return PolicyMode.READ_ONLY;
            }
        } catch (Exception ignored) {
            return PolicyMode.CUSTOM;
        }
        return PolicyMode.CUSTOM;
    }

    private static String formatServerHost(String serverUrl) {
        try {
            Uri uri = Uri.parse(serverUrl);
            String host = uri.getHost();
            if (host != null && !host.isEmpty()) {
                int port = uri.getPort();
                String hostPort = port > 0 ? (host + ":" + port) : host;
                if ("http".equalsIgnoreCase(uri.getScheme())) {
                    return hostPort + "（HTTP）";
                }
                return hostPort;
            }
        } catch (Exception ignored) {
            // Fall back to raw URL.
        }
        return serverUrl;
    }

    @Override
    @SuppressWarnings("deprecation")
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == REQ_MEDIA_PROJECTION) {
            if (resultCode != RESULT_OK || data == null) {
                Toast.makeText(this, "已取消屏幕共享授权", Toast.LENGTH_SHORT).show();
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
            Toast.makeText(this, "已开启单次屏幕共享（不持久保存）", Toast.LENGTH_SHORT).show();
            mainHandler.postDelayed(() -> refreshState(false), 400);
            return;
        }
        if (requestCode == REQ_PAIR_SCAN && resultCode == RESULT_OK && data != null) {
            String serverUrl = data.getStringExtra(QrScanActivity.EXTRA_SERVER_URL);
            String pairToken = data.getStringExtra(QrScanActivity.EXTRA_PAIR_TOKEN);
            if (serverUrl == null || pairToken == null) {
                showBanner(bannerPairError, getString(R.string.qr_scan_invalid));
                return;
            }
            inputServerUrl.setText(serverUrl);
            inputPairToken.setText(pairToken);
            // HTTP authorization is per scanned origin and cannot inherit a saved preference.
            if (serverUrl.regionMatches(true, 0, "http://", 0, 7)) {
                switchAllowHttp.setChecked(false);
                morePairExpanded = true;
                pairMoreContainer.setVisibility(View.VISIBLE);
                btnToggleMorePair.setText(R.string.toggle_more_options_hide);
                showBanner(bannerPairError, getString(R.string.qr_scan_http_warning));
            }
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

    private void hideKeyboard() {
        View focus = getCurrentFocus();
        if (focus != null) {
            InputMethodManager imm = (InputMethodManager) getSystemService(Context.INPUT_METHOD_SERVICE);
            if (imm != null) {
                imm.hideSoftInputFromWindow(focus.getWindowToken(), 0);
            }
            focus.clearFocus();
        }
    }

    private static void showBanner(TextView banner, String message) {
        banner.setText(message);
        banner.setVisibility(View.VISIBLE);
    }

    private static void hideBanner(TextView banner) {
        banner.setVisibility(View.GONE);
    }

    private static String safeMessage(Exception ex) {
        String msg = ex.getMessage();
        return (msg == null || msg.isEmpty()) ? ex.getClass().getSimpleName() : msg;
    }
}
