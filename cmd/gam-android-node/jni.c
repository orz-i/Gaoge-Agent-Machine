//go:build android && cgo

#include <jni.h>
#include <stdlib.h>

#include "_cgo_export.h"

static char *borrow_utf(JNIEnv *env, jstring value, const char **raw) {
    if (value == NULL) {
        *raw = NULL;
        return "";
    }
    *raw = (*env)->GetStringUTFChars(env, value, NULL);
    if (*raw == NULL) {
        return NULL;
    }
    return (char *)(*raw);
}

static void release_utf(JNIEnv *env, jstring value, const char *raw) {
    if (value != NULL && raw != NULL) {
        (*env)->ReleaseStringUTFChars(env, value, raw);
    }
}

static jstring finish_json(JNIEnv *env, char *result) {
    if (result == NULL) {
        return NULL;
    }
    jstring output = (*env)->NewStringUTF(env, result);
    GamNodeFreeString(result);
    return output;
}

static jstring call_one_string(JNIEnv *env, jstring arg, char *(*fn)(char *)) {
    const char *raw = NULL;
    char *value = borrow_utf(env, arg, &raw);
    if (value == NULL) {
        return NULL;
    }
    char *result = fn(value);
    release_utf(env, arg, raw);
    return finish_json(env, result);
}

JNIEXPORT jstring JNICALL Java_com_gaoge_gam_node_NativeNode_nativePair(
        JNIEnv *env,
        jclass clazz,
        jstring dataDir,
        jstring serverUrl,
        jstring pairToken,
        jstring deviceName,
        jboolean allowInsecureHttp,
        jstring identityJson) {
    (void)clazz;
    const char *rawDataDir = NULL;
    const char *rawServerUrl = NULL;
    const char *rawPairToken = NULL;
    const char *rawDeviceName = NULL;
    const char *rawIdentityJson = NULL;
    char *cDataDir = borrow_utf(env, dataDir, &rawDataDir);
    char *cServerUrl = cDataDir ? borrow_utf(env, serverUrl, &rawServerUrl) : NULL;
    char *cPairToken = cServerUrl ? borrow_utf(env, pairToken, &rawPairToken) : NULL;
    char *cDeviceName = cPairToken ? borrow_utf(env, deviceName, &rawDeviceName) : NULL;
    char *cIdentityJson = cDeviceName ? borrow_utf(env, identityJson, &rawIdentityJson) : NULL;
    char *result = NULL;
    if (cIdentityJson != NULL) {
        result = GamNodePair(
                cDataDir,
                cServerUrl,
                cPairToken,
                cDeviceName,
                allowInsecureHttp == JNI_TRUE ? 1 : 0,
                cIdentityJson);
    }
    release_utf(env, identityJson, rawIdentityJson);
    release_utf(env, deviceName, rawDeviceName);
    release_utf(env, pairToken, rawPairToken);
    release_utf(env, serverUrl, rawServerUrl);
    release_utf(env, dataDir, rawDataDir);
    return finish_json(env, result);
}

JNIEXPORT jstring JNICALL Java_com_gaoge_gam_node_NativeNode_nativeStart(
        JNIEnv *env, jclass clazz, jstring configJson) {
    (void)clazz;
    return call_one_string(env, configJson, GamNodeStart);
}

JNIEXPORT jstring JNICALL Java_com_gaoge_gam_node_NativeNode_nativeStop(
        JNIEnv *env, jclass clazz) {
    (void)clazz;
    return finish_json(env, GamNodeStop());
}

JNIEXPORT jstring JNICALL Java_com_gaoge_gam_node_NativeNode_nativeStatus(
        JNIEnv *env, jclass clazz, jstring dataDir) {
    (void)clazz;
    return call_one_string(env, dataDir, GamNodeStatus);
}

JNIEXPORT jstring JNICALL Java_com_gaoge_gam_node_NativeNode_nativeUpdateReadiness(
        JNIEnv *env, jclass clazz, jstring readinessJson) {
    (void)clazz;
    return call_one_string(env, readinessJson, GamNodeUpdateReadiness);
}

JNIEXPORT jstring JNICALL Java_com_gaoge_gam_node_NativeNode_nativeSavePolicy(
        JNIEnv *env, jclass clazz, jstring dataDir, jstring policyJson) {
    (void)clazz;
    const char *rawDataDir = NULL;
    const char *rawPolicyJson = NULL;
    char *cDataDir = borrow_utf(env, dataDir, &rawDataDir);
    char *cPolicyJson = cDataDir ? borrow_utf(env, policyJson, &rawPolicyJson) : NULL;
    char *result = NULL;
    if (cPolicyJson != NULL) {
        result = GamNodeSavePolicy(cDataDir, cPolicyJson);
    }
    release_utf(env, policyJson, rawPolicyJson);
    release_utf(env, dataDir, rawDataDir);
    return finish_json(env, result);
}

JNIEXPORT jstring JNICALL Java_com_gaoge_gam_node_NativeNode_nativeReadPolicy(
        JNIEnv *env, jclass clazz, jstring dataDir) {
    (void)clazz;
    return call_one_string(env, dataDir, GamNodeReadPolicy);
}

JNIEXPORT jstring JNICALL Java_com_gaoge_gam_node_NativeNode_nativePolicyTemplate(
        JNIEnv *env, jclass clazz, jstring identityJson) {
    (void)clazz;
    return call_one_string(env, identityJson, GamNodePolicyTemplate);
}

JNIEXPORT jstring JNICALL Java_com_gaoge_gam_node_NativeNode_nativeClearCredentials(
        JNIEnv *env, jclass clazz, jstring dataDir) {
    (void)clazz;
    return call_one_string(env, dataDir, GamNodeClearCredentials);
}

JNIEXPORT jstring JNICALL Java_com_gaoge_gam_node_NativeNode_nativeHasCredentials(
        JNIEnv *env, jclass clazz, jstring dataDir) {
    (void)clazz;
    return call_one_string(env, dataDir, GamNodeHasCredentials);
}
