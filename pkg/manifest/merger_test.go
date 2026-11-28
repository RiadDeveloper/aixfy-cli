package manifest

import (
	"io/ioutil"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeManifests(t *testing.T) {
	tempDir, err := ioutil.TempDir("", "manifest-test")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	mainContent := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-permission android:name="android.permission.INTERNET" />
    <application>
        <activity android:name=".MainActivity">
            <intent-filter>
                <action android:name="android.intent.action.MAIN" />
                <category android:name="android.intent.category.LAUNCHER" />
            </intent-filter>
        </activity>
    </application>
</manifest>`

	libContent1 := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" xmlns:tools="http://schemas.android.com/tools" package="com.example.lib1">
    <uses-permission android:name="android.permission.INTERNET" />
    <uses-permission android:name="android.permission.CAMERA" />
    <queries>
        <package android:name="com.example.other" />
        <intent>
            <action android:name="android.intent.action.SEND" />
        </intent>
    </queries>
    <application>
        <activity android:name="com.example.lib1.LibActivity" android:theme="@style/Theme.AppCompat" tools:node="replace" />
        <service android:name="com.example.lib1.LibService" />
        <meta-data android:name="some_key" android:value="${applicationId}" />
    </application>
</manifest>`

	libContent2 := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib2">
    <uses-permission android:name="android.permission.CAMERA" />
    <uses-permission android:name="android.permission.ACCESS_FINE_LOCATION" />
    <queries>
        <package android:name="com.example.other" />
        <provider android:authorities="com.example.lib2.provider" />
    </queries>
    <application>
        <activity android:name="com.example.lib1.LibActivity" />
        <activity android:name=".LibActivity2" />
        <receiver android:name="LibReceiver2" />
    </application>
</manifest>`

	mainPath := filepath.Join(tempDir, "AndroidManifest_main.xml")
	libPath1 := filepath.Join(tempDir, "AndroidManifest_lib1.xml")
	libPath2 := filepath.Join(tempDir, "AndroidManifest_lib2.xml")
	outputPath := filepath.Join(tempDir, "AndroidManifest_out.xml")

	if err := ioutil.WriteFile(mainPath, []byte(mainContent), 0644); err != nil {
		t.Fatalf("failed to write main manifest: %v", err)
	}
	if err := ioutil.WriteFile(libPath1, []byte(libContent1), 0644); err != nil {
		t.Fatalf("failed to write lib1 manifest: %v", err)
	}
	if err := ioutil.WriteFile(libPath2, []byte(libContent2), 0644); err != nil {
		t.Fatalf("failed to write lib2 manifest: %v", err)
	}

	err = Merge(mainPath, []string{libPath1, libPath2}, outputPath)
	if err != nil {
		t.Fatalf("Merge failed: %v", err)
	}

	outBytes, err := ioutil.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("failed to read output: %v", err)
	}
	outStr := string(outBytes)

	// Check permissions merging (deduplication)
	if !strings.Contains(outStr, `android:name="android.permission.INTERNET"`) {
		t.Error("Missing INTERNET permission")
	}
	if !strings.Contains(outStr, `android:name="android.permission.CAMERA"`) {
		t.Error("Missing CAMERA permission")
	}
	if !strings.Contains(outStr, `android:name="android.permission.ACCESS_FINE_LOCATION"`) {
		t.Error("Missing ACCESS_FINE_LOCATION permission")
	}
	// Verify INTERNET is only present once
	if strings.Count(outStr, `android:name="android.permission.INTERNET"`) != 1 {
		t.Errorf("Expected INTERNET permission to appear once, got %d", strings.Count(outStr, `android:name="android.permission.INTERNET"`))
	}
	// Verify CAMERA is only present once
	if strings.Count(outStr, `android:name="android.permission.CAMERA"`) != 1 {
		t.Errorf("Expected CAMERA permission to appear once, got %d", strings.Count(outStr, `android:name="android.permission.CAMERA"`))
	}

	// Check queries merging
	if !strings.Contains(outStr, "<queries>") {
		t.Error("Missing <queries> tag")
	}
	if strings.Count(outStr, `android:name="com.example.other"`) != 1 {
		t.Errorf("Expected queried package com.example.other to appear once, got %d", strings.Count(outStr, `android:name="com.example.other"`))
	}
	if !strings.Contains(outStr, `<action android:name="android.intent.action.SEND" />`) {
		t.Error("Missing intent action in queries")
	}
	if !strings.Contains(outStr, `android:authorities="com.example.lib2.provider"`) {
		t.Error("Missing queried provider authorities")
	}

	// Check application children merging & overrides
	if !strings.Contains(outStr, `android:name=".MainActivity"`) {
		t.Error("Missing MainActivity")
	}
	if !strings.Contains(outStr, `android:name="com.example.lib1.LibActivity"`) {
		t.Error("Missing LibActivity")
	}
	if !strings.Contains(outStr, `android:name="com.example.lib1.LibService"`) {
		t.Error("Missing LibService")
	}
	if !strings.Contains(outStr, `android:name="com.example.lib2.LibActivity2"`) {
		t.Error("Missing expanded LibActivity2")
	}
	if !strings.Contains(outStr, `android:name="com.example.lib2.LibReceiver2"`) {
		t.Error("Missing expanded LibReceiver2")
	}
	// Verify LibActivity is only present once
	if strings.Count(outStr, `android:name="com.example.lib1.LibActivity"`) != 1 {
		t.Errorf("Expected LibActivity to appear once, got %d", strings.Count(outStr, `android:name="com.example.lib1.LibActivity"`))
	}

	// Check placeholder replacement
	if !strings.Contains(outStr, `android:value="%packageName%"`) {
		t.Errorf("Placeholder ${applicationId} was not replaced by %%packageName%%")
	}
	if strings.Contains(outStr, "${applicationId}") {
		t.Error("Unreplaced ${applicationId} placeholder found")
	}

	// Check theme replacement
	if !strings.Contains(outStr, `android:theme="@android:style/Theme.Translucent.NoTitleBar"`) {
		t.Error("Theme replacement not applied")
	}
	if strings.Contains(outStr, `android:theme="@style/Theme.AppCompat"`) {
		t.Error("Original @style/Theme.AppCompat was not replaced")
	}

	// Check tools stripping
	if strings.Contains(outStr, "tools:") || strings.Contains(outStr, "xmlns:tools") {
		t.Error("Tools namespace or attributes were not stripped")
	}
}

// FP2-19: two authority-less <queries><provider> entries must fail
// loudly instead of the second being silently dropped against the
// first (a queries provider without android:authorities is invalid
// input — there is nothing to dedup on).
func TestMergeQueriesAuthoritylessProviderFails(t *testing.T) {
	tempDir, err := ioutil.TempDir("", "manifest-fp219")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)
	mainContent := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application></application>
</manifest>`
	libContent := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <queries>
        <provider android:exported="false" />
    </queries>
    <application></application>
</manifest>`
	mainPath := filepath.Join(tempDir, "main.xml")
	libPath := filepath.Join(tempDir, "lib.xml")
	outPath := filepath.Join(tempDir, "out.xml")
	if err := ioutil.WriteFile(mainPath, []byte(mainContent), 0644); err != nil {
		t.Fatalf("write main: %v", err)
	}
	if err := ioutil.WriteFile(libPath, []byte(libContent), 0644); err != nil {
		t.Fatalf("write lib: %v", err)
	}
	// One authority-less provider already fails: the merge must not
	// silently keep or drop invalid input.
	if err := Merge(mainPath, []string{libPath}, outPath); err == nil {
		t.Fatalf("authority-less queries provider merged without an error")
	} else if !strings.Contains(err.Error(), "authorities") {
		t.Fatalf("error must name the missing authorities, got: %v", err)
	}
	// Two providers with distinct authorities both survive, and an
	// identical pair still dedups to one.
	libContent2 := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib2">
    <queries>
        <provider android:authorities="com.example.a" />
        <provider android:authorities="com.example.b" />
    </queries>
    <application></application>
</manifest>`
	libPath2 := filepath.Join(tempDir, "lib2.xml")
	if err := ioutil.WriteFile(libPath2, []byte(libContent2), 0644); err != nil {
		t.Fatalf("write lib2: %v", err)
	}
	if err := Merge(mainPath, []string{libPath2, libPath2}, outPath); err != nil {
		t.Fatalf("distinct-authority providers must merge: %v", err)
	}
	out, err := ioutil.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read out: %v", err)
	}
	if strings.Count(string(out), `android:authorities="com.example.a"`) != 1 ||
		strings.Count(string(out), `android:authorities="com.example.b"`) != 1 {
		t.Fatalf("distinct providers did not both survive once:\n%s", out)
	}
}
