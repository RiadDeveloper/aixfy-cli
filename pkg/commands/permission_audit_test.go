package commands

import (
	"encoding/json"
	"strings"
	"testing"

	"aixfy/pkg/utils"
)

// Permission audit tests: the audit is exercised through
// auditPermissions (the pure decision — what the build prints),
// so every case asserts on the exact warning text, including the
// silent ones. Sources are passed as display path -> contents, so
// no temp dirs are needed; declared sets are built the way
// declaredPermissions builds them from component build infos.

const permSrcFile = "src/com/example/perm/Perm.java"

func permDeclared(names ...string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[normalizePermissionName(n)] = true
	}
	return out
}

func permAudit(t *testing.T, sources map[string]string, declaredAll, declaredUncond map[string]bool) permissionAuditResult {
	t.Helper()
	return auditPermissions(sources, declaredAll, declaredUncond)
}

func permMissingText(t *testing.T, res permissionAuditResult) string {
	t.Helper()
	return permissionMissingWarningText(res.missing)
}

func permUnusedText(t *testing.T, res permissionAuditResult) string {
	t.Helper()
	return permissionUnusedWarningText(res.unused)
}

func TestPermissionLocationMissingNamesPermissionCallAndLine(t *testing.T) {
	src := `package com.example.perm;
import android.location.LocationManager;
public class Perm {
  public void Track() {
    locationManager.requestLocationUpdates(LocationManager.GPS_PROVIDER, 0, 0, listener);
  }
}`
	res := permAudit(t, map[string]string{permSrcFile: src}, permDeclared(), permDeclared())
	if len(res.missing) != 1 {
		t.Fatalf("want 1 missing permission, got %+v", res.missing)
	}
	got := permMissingText(t, res)
	for _, want := range []string{
		"MISSING PERMISSIONS: 1 API call needs a permission",
		"ACCESS_FINE_LOCATION or ACCESS_COARSE_LOCATION needs",
		"requestLocationUpdates() in src/com/example/perm/Perm.java:5",
		"SecurityException",
		"@UsesPermissions",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("warning is missing %q:\n%s", want, got)
		}
	}
	if len(res.unused) != 0 {
		t.Fatalf("missing-only case warned unused too: %v", res.unused)
	}
}

func TestPermissionLocationEitherPermissionSatisfies(t *testing.T) {
	src := `package com.example.perm;
public class Perm {
  public void Track() {
    lm.getLastKnownLocation(LocationManager.GPS_PROVIDER);
  }
}`
	for _, perm := range []string{
		"android.permission.ACCESS_FINE_LOCATION",
		"android.permission.ACCESS_COARSE_LOCATION",
	} {
		declared := permDeclared(perm)
		res := permAudit(t, map[string]string{permSrcFile: src}, declared, declared)
		if len(res.missing) != 0 {
			t.Fatalf("permission %s should satisfy the location call, got missing %+v", perm, res.missing)
		}
		if len(res.unused) != 0 {
			t.Fatalf("permission %s should count as used, got unused %v", perm, res.unused)
		}
	}
}

func TestPermissionCameraDeclaredWithoutCallWarnsUnused(t *testing.T) {
	src := `package com.example.perm;
public class Perm {
  public String Hello() { return "hi"; }
}`
	declared := permDeclared("android.permission.CAMERA")
	res := permAudit(t, map[string]string{permSrcFile: src}, declared, declared)
	if len(res.missing) != 0 {
		t.Fatalf("no calls, so nothing missing — got %+v", res.missing)
	}
	got := permUnusedText(t, res)
	for _, want := range []string{
		"UNUSED PERMISSIONS: 1 declared permission has no matching API call",
		"  - CAMERA (no Camera.open(), openCamera(), android.hardware.Camera or CameraDevice call found)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("warning is missing %q:\n%s", want, got)
		}
	}
}

func TestPermissionCameraDeclaredWithCallStaysSilent(t *testing.T) {
	src := `package com.example.perm;
public class Perm {
  public void Snap() {
    Camera camera = Camera.open();
  }
}`
	declared := permDeclared("android.permission.CAMERA")
	res := permAudit(t, map[string]string{permSrcFile: src}, declared, declared)
	if len(res.missing) != 0 || len(res.unused) != 0 {
		t.Fatalf("declared + matching call should stay silent, got %+v", res)
	}
	if got := permMissingText(t, res); got != "" {
		t.Fatalf("unexpected missing warning:\n%s", got)
	}
	if got := permUnusedText(t, res); got != "" {
		t.Fatalf("unexpected unused warning:\n%s", got)
	}
}

func TestPermissionConditionalCountsAsDeclaredForMissingNotUnused(t *testing.T) {
	// A conditional ACCESS_FINE_LOCATION (per-block) satisfies a
	// location call, and a conditional-only CAMERA is never
	// flagged as unused — it belongs to its block.
	src := `package com.example.perm;
public class Perm {
  public void Track() {
    lm.requestLocationUpdates("gps", 0, 0, listener);
  }
}`
	declaredAll := permDeclared("android.permission.ACCESS_FINE_LOCATION", "android.permission.CAMERA")
	declaredUncond := permDeclared()
	res := permAudit(t, map[string]string{permSrcFile: src}, declaredAll, declaredUncond)
	if len(res.missing) != 0 {
		t.Fatalf("conditional location permission should satisfy the call, got %+v", res.missing)
	}
	if len(res.unused) != 0 {
		t.Fatalf("conditional-only permissions must never warn unused, got %v", res.unused)
	}
}

func TestPermissionAmbiguousCallSitesStaySilent(t *testing.T) {
	src := `package com.example.perm;
import android.location.LocationManager;
import android.hardware.Camera;
import android.content.Intent;
public class Perm {
  // Camera.open() in a comment is not a call.
  /* requestLocationUpdates() in a block comment either. */
  private LocationManager locationManager;
  public void Dial() {
    Intent intent = new Intent(Intent.ACTION_DIAL, Uri.parse("tel:123"));
    String note = "Camera.open() inside a string is not a call either";
    checkSelfPermission(Manifest.permission.CAMERA);
    Object lock = new Object();
    lock.notify();
  }
}`
	res := permAudit(t, map[string]string{permSrcFile: src}, permDeclared(), permDeclared())
	if len(res.missing) != 0 {
		t.Fatalf("ambiguous call-sites must not warn, got %+v", res.missing)
	}
	if got := permMissingText(t, res); got != "" {
		t.Fatalf("unexpected missing warning:\n%s", got)
	}
}

func TestPermissionMediaStoreIntentAndExtraStaySilent(t *testing.T) {
	// Delegating to another app needs no permission: a camera
	// capture intent and a calendar intent extra are not
	// provider access, even though they name MediaStore /
	// CalendarContract.
	src := `package com.example.perm;
public class Perm {
  public void Snap() {
    Intent i = new Intent(MediaStore.ACTION_IMAGE_CAPTURE);
  }
  public void AddEvent() {
    Intent i = new Intent(Intent.ACTION_INSERT);
    i.putExtra(CalendarContract.EXTRA_EVENT_BEGIN_TIME, 0L);
  }
}`
	res := permAudit(t, map[string]string{permSrcFile: src}, permDeclared(), permDeclared())
	if len(res.missing) != 0 {
		t.Fatalf("intent delegation must not warn, got %+v", res.missing)
	}
}

func TestPermissionMediaStoreQueryNeedsStorageGroup(t *testing.T) {
	src := `package com.example.perm;
public class Perm {
  public void List() {
    Cursor c = resolver.query(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, null, null, null, null);
  }
}`
	res := permAudit(t, map[string]string{permSrcFile: src}, permDeclared(), permDeclared())
	if len(res.missing) != 1 {
		t.Fatalf("want 1 missing permission, got %+v", res.missing)
	}
	got := permMissingText(t, res)
	if !strings.Contains(got, "READ_EXTERNAL_STORAGE (or READ_MEDIA_IMAGES / READ_MEDIA_VIDEO / READ_MEDIA_AUDIO on Android 13+) needs") {
		t.Fatalf("storage warning must name the permission group:\n%s", got)
	}
	if !strings.Contains(got, "MediaStore in src/com/example/perm/Perm.java:4") {
		t.Fatalf("storage warning must name the call and line:\n%s", got)
	}
	// Any one of the group satisfies it.
	declared := permDeclared("android.permission.READ_MEDIA_IMAGES")
	res = permAudit(t, map[string]string{permSrcFile: src}, declared, declared)
	if len(res.missing) != 0 {
		t.Fatalf("READ_MEDIA_IMAGES should satisfy the storage call, got %+v", res.missing)
	}
	if len(res.unused) != 0 {
		t.Fatalf("storage permissions are never flagged unused, got %v", res.unused)
	}
}

func TestPermissionSmsMissingAndSatisfied(t *testing.T) {
	src := `package com.example.perm;
public class Perm {
  public void Text() {
    SmsManager.getDefault().sendTextMessage("+123", null, "hi", null, null);
  }
}`
	res := permAudit(t, map[string]string{permSrcFile: src}, permDeclared(), permDeclared())
	got := permMissingText(t, res)
	if !strings.Contains(got, "SEND_SMS needs: sendTextMessage()") {
		t.Fatalf("SMS warning must name the permission and the call:\n%s", got)
	}
	declared := permDeclared("android.permission.SEND_SMS")
	res = permAudit(t, map[string]string{permSrcFile: src}, declared, declared)
	if len(res.missing) != 0 || len(res.unused) != 0 {
		t.Fatalf("declared SEND_SMS with a matching call should stay silent, got %+v", res)
	}
}

func TestPermissionContactsWriteIsPossiblyNotDefinite(t *testing.T) {
	src := `package com.example.perm;
public class Perm {
  public void Add() {
    resolver.insert(ContactsContract.Contacts.CONTENT_URI, values);
  }
}`
	// READ_CONTACTS declared covers the read side, but the write
	// is only "possibly" needed — the line could be a delete of
	// a row the caller already owns. Either way it must warn,
	// and it must say so.
	declared := permDeclared("android.permission.READ_CONTACTS")
	res := permAudit(t, map[string]string{permSrcFile: src}, declared, declared)
	got := permMissingText(t, res)
	if !strings.Contains(got, "WRITE_CONTACTS possibly needs") {
		t.Fatalf("contacts write must warn as possibly needed:\n%s", got)
	}
	if !strings.Contains(got, "only a write to the contacts provider needs it") {
		t.Fatalf("contacts write warning must carry its note:\n%s", got)
	}
	if len(res.unused) != 0 {
		t.Fatalf("READ_CONTACTS is used by the ContactsContract reference, got unused %v", res.unused)
	}
}

func TestPermissionNotifyIsPossiblyAndNeverUnused(t *testing.T) {
	src := `package com.example.perm;
public class Perm {
  public void Ping() {
    notificationManager.notify(1, notification);
  }
}`
	res := permAudit(t, map[string]string{permSrcFile: src}, permDeclared(), permDeclared())
	got := permMissingText(t, res)
	if !strings.Contains(got, "POST_NOTIFICATIONS possibly needs") {
		t.Fatalf("notify must warn as possibly needed:\n%s", got)
	}
	if !strings.Contains(got, "silently dropped") {
		t.Fatalf("notify warning must say it is not a crash:\n%s", got)
	}
	// Declared without any notify call: never flagged unused —
	// POST_NOTIFICATIONS is not in the auditable set.
	declared := permDeclared("android.permission.POST_NOTIFICATIONS")
	res = permAudit(t, map[string]string{"src/com/example/perm/Empty.java": "package com.example.perm;\npublic class Empty {}"}, declared, declared)
	if len(res.unused) != 0 {
		t.Fatalf("POST_NOTIFICATIONS must never warn unused, got %v", res.unused)
	}
}

func TestPermissionInternetDeclaredWithoutCallNeverWarnsUnused(t *testing.T) {
	// INTERNET / ACCESS_NETWORK_STATE are the classic
	// library-needed permissions: declared for an SDK, with no
	// call-site in the extension's own source. Never flagged.
	src := `package com.example.perm;
public class Perm {
  public String Hello() { return "hi"; }
}`
	declared := permDeclared("android.permission.INTERNET", "android.permission.ACCESS_NETWORK_STATE")
	res := permAudit(t, map[string]string{permSrcFile: src}, declared, declared)
	if len(res.missing) != 0 || len(res.unused) != 0 {
		t.Fatalf("library-style permissions must never warn unused, got %+v", res)
	}
}

func TestPermissionKotlinPropertyFormsMatch(t *testing.T) {
	src := `package com.example.perm
class Perm {
  fun Number(): String? {
    return telephonyManager.line1Number
  }
  fun Bonded(): Set<BluetoothDevice> {
    return bluetoothAdapter.bondedDevices
  }
}`
	res := permAudit(t, map[string]string{"src/com/example/perm/Perm.kt": src}, permDeclared(), permDeclared())
	got := permMissingText(t, res)
	if !strings.Contains(got, "READ_PHONE_STATE needs: TelephonyManager.line1Number") {
		t.Fatalf("Kotlin property form must warn for the phone number:\n%s", got)
	}
	if !strings.Contains(got, "BLUETOOTH_CONNECT needs: BluetoothAdapter.bondedDevices") {
		t.Fatalf("Kotlin property form must warn for bonded devices:\n%s", got)
	}
}

func TestPermissionXtendSourceIsScanned(t *testing.T) {
	src := `package com.example.perm
class Perm {
  def snap() {
    val camera = Camera.open()
  }
}`
	res := permAudit(t, map[string]string{"src/com/example/perm/Perm.xtend": src}, permDeclared(), permDeclared())
	got := permMissingText(t, res)
	if !strings.Contains(got, "CAMERA needs: Camera.open()") {
		t.Fatalf("Xtend sources must be scanned:\n%s", got)
	}
}

// An Xtend ”'...”' rich string is template text, not code: an
// API name mentioned in it must never warn. The multi-line shape
// is the one that broke: without a rich-string state the char
// state ends at the first newline and every later line is scanned
// as code (FR-1).
func TestPermissionXtendRichStringStaysSilent(t *testing.T) {
	src := "package com.example.perm\n" +
		"class Perm {\n" +
		"  def String HelpText() {\n" +
		"    '''\n" +
		"      Use getLastKnownLocation() to find the device.\n" +
		"      Or Camera.open() to take a photo.\n" +
		"    '''\n" +
		"  }\n" +
		"}\n"
	res := permAudit(t, map[string]string{"src/com/example/perm/Perm.xtend": src}, permDeclared(), permDeclared())
	if len(res.missing) != 0 {
		t.Fatalf("rich-string text must not warn, got %+v", res.missing)
	}
}

// An apostrophe inside the rich text must not end the string
// early and expose the rest as code.
func TestPermissionXtendRichStringApostropheStaysSilent(t *testing.T) {
	src := "package com.example.perm\n" +
		"class Perm {\n" +
		"  def String HelpText() {\n" +
		"    '''\n" +
		"      The device's location comes from getLastKnownLocation().\n" +
		"    '''\n" +
		"  }\n" +
		"}\n"
	res := permAudit(t, map[string]string{"src/com/example/perm/Perm.xtend": src}, permDeclared(), permDeclared())
	if len(res.missing) != 0 {
		t.Fatalf("rich-string text with an apostrophe must not warn, got %+v", res.missing)
	}
}

// The state must exit at the closing ”': a real call on the next
// line still warns, at the right line number (the newlines inside
// the string are preserved).
func TestPermissionXtendRichStringRealCallAfterStillWarns(t *testing.T) {
	src := "package com.example.perm\n" +
		"class Perm {\n" +
		"  def String HelpText() {\n" +
		"    '''\n" +
		"      Use getLastKnownLocation() to find the device.\n" +
		"    '''\n" +
		"  }\n" +
		"  def snap() {\n" +
		"    val camera = Camera.open()\n" +
		"  }\n" +
		"}\n"
	res := permAudit(t, map[string]string{"src/com/example/perm/Perm.xtend": src}, permDeclared(), permDeclared())
	got := permMissingText(t, res)
	if !strings.Contains(got, "CAMERA needs: Camera.open()") || !strings.Contains(got, "Perm.xtend:9") {
		t.Fatalf("real call after a rich string must warn at line 9:\n%s", got)
	}
	if strings.Contains(got, "getLastKnownLocation") {
		t.Fatalf("rich-string text must not warn:\n%s", got)
	}
}

func TestPermissionMultipleMissingGroupedAndCounted(t *testing.T) {
	src := `package com.example.perm;
public class Perm {
  public void A() {
    locationManager.requestLocationUpdates("gps", 0, 0, listener);
    locationManager.getLastKnownLocation("gps");
  }
  public void B() {
    SmsManager.getDefault().sendTextMessage("+123", null, "hi", null, null);
  }
}`
	res := permAudit(t, map[string]string{permSrcFile: src}, permDeclared(), permDeclared())
	if len(res.missing) != 2 {
		t.Fatalf("want 2 missing permissions (location grouped, SMS separate), got %+v", res.missing)
	}
	got := permMissingText(t, res)
	if !strings.Contains(got, "MISSING PERMISSIONS: 2 API calls need permissions") {
		t.Fatalf("heading must count both:\n%s", got)
	}
	if !strings.Contains(got, "(+1 more call site)") {
		t.Fatalf("location rule must count its second call-site:\n%s", got)
	}
}

func TestNormalizePermissionName(t *testing.T) {
	cases := map[string]string{
		"android.permission.CAMERA":       "android.permission.CAMERA",
		"CAMERA":                          "android.permission.CAMERA",
		"  android.permission.INTERNET  ": "android.permission.INTERNET",
		`<uses-permission android:name="android.permission.CAMERA" />`:     "android.permission.CAMERA",
		`<uses-permission-sdk-23 android:name="android.permission.FOO" />`: "android.permission.FOO",
		"":                    "",
		"   ":                 "",
		`<uses-permission />`: "",
	}
	for in, want := range cases {
		if got := normalizePermissionName(in); got != want {
			t.Fatalf("normalizePermissionName(%q): want %q, got %q", in, want, got)
		}
	}
}

func TestDeclaredPermissionsSplitsConditional(t *testing.T) {
	infos := []utils.ComponentBuildInfo{
		{
			Type:        "com.example.perm.Perm",
			Permissions: []string{"android.permission.CAMERA", "android.permission.INTERNET"},
			PermissionConstraints: map[string]utils.PermissionConstraint{
				"android.permission.WRITE_EXTERNAL_STORAGE": {MaxSdkVersion: 28},
			},
			Conditionals: map[string]map[string]json.RawMessage{
				"permissions": {
					"Track": json.RawMessage(`["android.permission.ACCESS_FINE_LOCATION"]`),
				},
			},
		},
	}
	uncond, all := declaredPermissions(infos)
	for _, p := range []string{
		"android.permission.CAMERA",
		"android.permission.INTERNET",
		"android.permission.WRITE_EXTERNAL_STORAGE",
	} {
		if !uncond[p] || !all[p] {
			t.Fatalf("permission %s should be in both sets", p)
		}
	}
	if uncond["android.permission.ACCESS_FINE_LOCATION"] {
		t.Fatalf("conditional permission must not be in the unconditional set")
	}
	if !all["android.permission.ACCESS_FINE_LOCATION"] {
		t.Fatalf("conditional permission must be in the full set")
	}
}

func TestSanitizeSourceKeepsLineNumbers(t *testing.T) {
	src := "line1 // comment with \"quote\"\n/* block\ncomment */ line3\nString s = \"http://x\";\nchar c = 'x';\n"
	got := sanitizeSource(src)
	if strings.Count(got, "\n") != strings.Count(src, "\n") {
		t.Fatalf("sanitizer must preserve newlines: got %q", got)
	}
	for _, want := range []string{"line1", "line3", "String s", "char c"} {
		if !strings.Contains(got, want) {
			t.Fatalf("sanitizer dropped code %q: got %q", want, got)
		}
	}
	for _, gone := range []string{"comment", "http", "quote"} {
		if strings.Contains(got, gone) {
			t.Fatalf("sanitizer left %q in place: got %q", gone, got)
		}
	}
}
