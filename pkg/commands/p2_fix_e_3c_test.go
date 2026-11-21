package commands

// P2 fix-E repro test (2026-11-21, T4 aarrename 3c): intentNames only
// matched double-quoted android:name, so a single-quoted manifest
// name was relocated instead of kept as an intent string.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFixE_IntentNamesSingleQuotes(t *testing.T) {
	dir := t.TempDir()
	manifest := `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.a">
  <application>
    <activity android:name="com.example.a.MainActivity">
      <intent-filter>
        <action android:name='com.example.a.MainActivity' />
        <action android:name="com.example.a.MainActivity" />
        <category android:name='com.example.a.MAIN' />
      </intent-filter>
    </activity>
  </application>
</manifest>`
	if err := os.WriteFile(filepath.Join(dir, "AndroidManifest.xml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	bc := &BuildCommand{}
	classMap := map[string]string{"com.example.a.MainActivity": "com.x.repacked.com.example.a.MainActivity"}
	keep := bc.intentNames(dir, classMap)
	if !keep["com.example.a.MainActivity"] {
		t.Fatalf("single-quoted android:name='com.example.a.MainActivity' must be kept as an intent name, got %v", keep)
	}
}
