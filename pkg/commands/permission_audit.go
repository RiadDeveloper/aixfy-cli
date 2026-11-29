// Permission audit: after a build, compare the Android API calls in
// the extension's own source against the permissions it declares,
// in one collected warning block. Warning only — never a build
// failure.
//
// Why this matters (grounded in MIT's own code, appinventor-sources):
// @UsesPermissions is only a declaration. The annotation processor
// (ComponentProcessor) copies permissionNames()/value()/constraint
// names into the "permissions" array of component_build_infos.json,
// LoadComponentInfo.loadJsonInfo reads that array into
// permissionsNeeded, and CreateManifest writes every entry verbatim
// as a <uses-permission> in the app manifest. Nothing anywhere in
// that chain checks whether the extension's code actually needs the
// permissions it declares, or declares the ones its API calls need.
// A missing permission is found out at runtime, as a
// SecurityException thrown from the block that made the call — the
// extension compiles, imports and loads fine, then crashes when
// used. A declared-but-unused permission is the opposite failure:
// it is requested from the user (and declared to Play) for nothing.
//
// Source of truth for what is declared:
// component_build_infos.json, the file the processor just wrote —
// the SAME data MIT's build server reads. The processor already
// merged the two ways a permission can be declared, so this audit
// never re-parses the annotation or the manifest:
//   - @UsesPermissions: permissionNames() (comma-split) + value()
//   - every @PermissionConstraint name (uses/Collect.kt — a
//     permission named only by a constraint is added, as MIT's
//     UsesPermissions javadoc promises), walked up the superclass
//     chain, parent-first, child wins.
//   - src/AndroidManifest.xml <uses-permission> (plus the
//     -sdk-23/-sdk-m variants) and the same elements from
//     dependency AAR manifests, read off the merged manifest
//     (emit/BuildInfo.kt xmlStr returns the bare permission name
//     for a uses-permission element, so annotation and manifest
//     entries arrive in the same bare form and cannot be told
//     apart here).
//
// Conditional (@UsesPermissions on a block) permissions land in
// build infos under "conditionals" -> "permissions" -> block name.
// MIT only grants those when the block is used
// (LoadComponentInfo.mergeConditionals), so they count as declared
// for the missing direction — warning that a conditional permission
// is missing would be wrong when the block that needs it is the one
// that declares it — but they are never flagged as unused: a
// conditional permission belongs to its block, and this audit does
// not track which block a call-site lives in.
//
// Source of truth for what is needed: a small mapping table from
// Android API call-sites to permissions (permissionRules below),
// matched against the extension's own .java/.kt/.xtend sources
// under src/ — the sources the build just compiled. A simple
// line-based call-site scan, not a parser: comments, string and
// char literals, and import lines are stripped first, so a
// // Camera.open() in a comment, a "Camera.open()" in a log
// message, or an import of android.hardware.Camera never counts
// as a call. Dependency code is never scanned: a library's API
// calls are the library's business, and its permissions arrive
// through its own manifest, merged above.
//
// False positives are the enemy of an audit like this — a noisy
// audit is one developers ignore — so the table is deliberately
// narrow, in three ways:
//   - A rule matches only a call that really needs the permission.
//     A type name alone never counts (a LocationManager field, a
//     BluetoothAdapter.getDefaultAdapter() with no further call, a
//     MediaRecorder that never sets an audio source), and
//     lookalikes are excluded: ACTION_DIAL needs no permission
//     (only ACTION_CALL does), a MediaStore.ACTION_IMAGE_CAPTURE
//     intent delegates to the camera app and needs no storage
//     permission, and a CalendarContract.EXTRA_EVENT_BEGIN_TIME
//     intent extra needs no calendar permission — so the
//     MediaStore/CalendarContract rules match only the provider
//     collections (Images/Video/Audio/Files/Downloads,
//     Events/Calendars/Attendees/...), never the bare class name.
//     startScan() is not matched at all: it is ambiguous between
//     WifiManager (needs location) and BluetoothLeScanner (needs
//     BLUETOOTH_SCAN).
//   - Where the call leaves a real choice, ANY of the permissions
//     satisfies the rule: location calls accept
//     ACCESS_FINE_LOCATION or ACCESS_COARSE_LOCATION, storage
//     calls accept READ_EXTERNAL_STORAGE or any READ_MEDIA_*.
//   - Where the match itself is ambiguous, the warning says
//     "possibly needs" instead of "needs" (a contacts/calendar
//     write, a notification post — which on Android 13+ is
//     silently dropped, not a crash), and where the table cannot
//     decide at all it stays silent: a permission nothing in the
//     table maps to (INTERNET for a library's network use, a
//     manifest receiver's RECEIVE_SMS, FOREGROUND_SERVICE, ...)
//     is never flagged as missing, and the unused direction only
//     ever flags permissions the table can map to an API call —
//     INTERNET, ACCESS_NETWORK_STATE, the wifi-state permissions,
//     POST_NOTIFICATIONS and the storage group are never flagged
//     as unused, because libraries and manifest components use
//     those without any call-site in the extension's own source.
//
// The table covers the common dangerous permissions and the few
// normal ones the task names (INTERNET, ACCESS_NETWORK_STATE,
// ACCESS_WIFI_STATE, CHANGE_WIFI_STATE). It does not try to map
// all of Android: VIBRATE, NFC, USE_BIOMETRIC, FOREGROUND_SERVICE
// and the install-time / signature permissions are out of scope,
// as are permissions only a manifest component (receiver,
// service) can need. What the table covers, and what it
// deliberately leaves out, is listed in the README section.
package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"aixfy/pkg/utils"
)

// permPrefix is prepended to a declared permission written as a
// bare short name ("CAMERA") — MIT writes full names, but a
// short name is unambiguous and matching it is friendlier than
// ignoring it.
const permPrefix = "android.permission."

// permPattern is one call-site shape for a rule: re is matched
// against one sanitized source line, label names the call the
// warning prints (e.g. "requestLocationUpdates()").
type permPattern struct {
	re    *regexp.Regexp
	label string
}

// permissionRule maps a family of API calls to the permissions
// that satisfy it. Needs holds full permission names; when there
// is more than one, ANY one declared satisfies the rule.
// NeedsLabel is how the missing warning names them. Possibly is
// set when the call-site match is ambiguous — the warning then
// says "possibly needs". Note is extra context appended to the
// missing warning (empty when the label already says it all).
// UnusedWarn marks the rules whose permissions the unused
// direction may flag: only rules whose permission is tied to a
// direct API call in the extension's own code, never one a
// library or a manifest component can need on its own.
type permissionRule struct {
	id         string
	needs      []string
	needsLabel string
	patterns   []permPattern
	possibly   bool
	note       string
	unusedWarn bool
}

func permPat(pattern, label string) permPattern {
	return permPattern{re: regexp.MustCompile(pattern), label: label}
}

func permRule(id string, needs []string, needsLabel string, patterns []permPattern, possibly bool, note string, unusedWarn bool) permissionRule {
	return permissionRule{
		id:         id,
		needs:      needs,
		needsLabel: needsLabel,
		patterns:   patterns,
		possibly:   possibly,
		note:       note,
		unusedWarn: unusedWarn,
	}
}

// permissionRules is the whole mapping table. Each rule's
// patterns are written against the sanitized line (comments,
// strings and imports removed), so a pattern never has to defend
// itself against a comment or a string literal.
var permissionRules = []permissionRule{
	permRule("location",
		[]string{"android.permission.ACCESS_FINE_LOCATION", "android.permission.ACCESS_COARSE_LOCATION"},
		"ACCESS_FINE_LOCATION or ACCESS_COARSE_LOCATION",
		[]permPattern{
			permPat(`requestLocationUpdates\s*\(`, "requestLocationUpdates()"),
			permPat(`getLastKnownLocation\s*\(`, "getLastKnownLocation()"),
			permPat(`requestSingleUpdate\s*\(`, "requestSingleUpdate()"),
			permPat(`getCurrentLocation\s*\(`, "getCurrentLocation()"),
			permPat(`addProximityAlert\s*\(`, "addProximityAlert()"),
			permPat(`getLastLocation\s*\(`, "getLastLocation()"),
			permPat(`getAllCellInfo\s*\(`, "getAllCellInfo()"),
			permPat(`\bFusedLocationProviderClient\b`, "FusedLocationProviderClient"),
		}, false, "", true),
	permRule("camera",
		[]string{"android.permission.CAMERA"},
		"CAMERA",
		[]permPattern{
			permPat(`Camera\.open\s*\(`, "Camera.open()"),
			permPat(`openCamera\s*\(`, "openCamera()"),
			permPat(`\bandroid\.hardware\.Camera\b`, "android.hardware.Camera"),
			permPat(`\bCameraDevice\b`, "CameraDevice"),
		}, false, "", true),
	permRule("telephony",
		[]string{"android.permission.READ_PHONE_STATE"},
		"READ_PHONE_STATE",
		[]permPattern{
			permPat(`getDeviceId\s*\(`, "getDeviceId()"),
			permPat(`getImei\s*\(`, "getImei()"),
			permPat(`getMeid\s*\(`, "getMeid()"),
			permPat(`getLine1Number\s*\(`, "getLine1Number()"),
			permPat(`getSubscriberId\s*\(`, "getSubscriberId()"),
			permPat(`getSimSerialNumber\s*\(`, "getSimSerialNumber()"),
			// Kotlin property forms of the same getters.
			permPat(`\.deviceId\b`, "TelephonyManager.deviceId"),
			permPat(`\.imei\b`, "TelephonyManager.imei"),
			permPat(`\.line1Number\b`, "TelephonyManager.line1Number"),
			permPat(`\.subscriberId\b`, "TelephonyManager.subscriberId"),
			permPat(`\.simSerialNumber\b`, "TelephonyManager.simSerialNumber"),
		}, false, "", true),
	permRule("contacts-read",
		[]string{"android.permission.READ_CONTACTS"},
		"READ_CONTACTS",
		[]permPattern{
			// Only the provider collections: a ContactsContract
			// reference is always a provider query.
			permPat(`\bContactsContract\.`, "ContactsContract"),
		}, false, "", true),
	permRule("contacts-write",
		[]string{"android.permission.WRITE_CONTACTS"},
		"WRITE_CONTACTS",
		[]permPattern{
			// A write needs the provider name and the write call
			// on the same line — a ContactsContract read on one
			// line and an unrelated insert() on another is not
			// a contacts write.
			permPat(`ContactsContract.*\.(insert|update|delete)\s*\(`, "ContactsContract insert/update/delete"),
			permPat(`\.(insert|update|delete)\s*\(.*ContactsContract`, "ContactsContract insert/update/delete"),
		}, true, "only a write to the contacts provider needs it — a read needs READ_CONTACTS", true),
	permRule("calendar-read",
		[]string{"android.permission.READ_CALENDAR"},
		"READ_CALENDAR",
		[]permPattern{
			// Only the provider collections, never the bare class:
			// CalendarContract.EXTRA_EVENT_BEGIN_TIME and friends
			// are intent extras for launching the calendar app,
			// which needs no permission at all.
			permPat(`\bCalendarContract\.(Events|Calendars|Attendees|Reminders|Instances|CalendarAlerts)\b`, "CalendarContract"),
		}, false, "", true),
	permRule("calendar-write",
		[]string{"android.permission.WRITE_CALENDAR"},
		"WRITE_CALENDAR",
		[]permPattern{
			permPat(`CalendarContract\.(Events|Calendars|Attendees|Reminders|Instances|CalendarAlerts)\b.*\.(insert|update|delete)\s*\(`, "CalendarContract insert/update/delete"),
			permPat(`\.(insert|update|delete)\s*\(.*CalendarContract\.(Events|Calendars|Attendees|Reminders|Instances|CalendarAlerts)\b`, "CalendarContract insert/update/delete"),
		}, true, "only a write to the calendar provider needs it — a read needs READ_CALENDAR", true),
	permRule("storage",
		[]string{"android.permission.READ_EXTERNAL_STORAGE", "android.permission.READ_MEDIA_IMAGES", "android.permission.READ_MEDIA_VIDEO", "android.permission.READ_MEDIA_AUDIO"},
		"READ_EXTERNAL_STORAGE (or READ_MEDIA_IMAGES / READ_MEDIA_VIDEO / READ_MEDIA_AUDIO on Android 13+)",
		[]permPattern{
			// Only the provider collections, never the bare class:
			// a MediaStore.ACTION_IMAGE_CAPTURE intent delegates
			// to the camera app and needs no storage permission.
			permPat(`\bMediaStore\.(Images|Video|Audio|Files|Downloads)\b`, "MediaStore"),
			permPat(`getExternalStorageDirectory\s*\(`, "Environment.getExternalStorageDirectory()"),
			permPat(`getExternalStoragePublicDirectory\s*\(`, "Environment.getExternalStoragePublicDirectory()"),
		}, false, "", false),
	permRule("audio-record",
		[]string{"android.permission.RECORD_AUDIO"},
		"RECORD_AUDIO",
		[]permPattern{
			permPat(`setAudioSource\s*\(`, "setAudioSource()"),
			permPat(`\bAudioRecord\s*\(`, "AudioRecord()"),
			permPat(`\bSpeechRecognizer\b`, "SpeechRecognizer"),
			permPat(`MediaRecorder\.AudioSource\b`, "MediaRecorder.AudioSource"),
		}, false, "", true),
	permRule("bluetooth-connect",
		[]string{"android.permission.BLUETOOTH_CONNECT"},
		"BLUETOOTH_CONNECT",
		[]permPattern{
			permPat(`getBondedDevices\s*\(`, "getBondedDevices()"),
			permPat(`startDiscovery\s*\(`, "startDiscovery()"),
			permPat(`cancelDiscovery\s*\(`, "cancelDiscovery()"),
			permPat(`createBond\s*\(`, "createBond()"),
			permPat(`\.bondedDevices\b`, "BluetoothAdapter.bondedDevices"),
		}, false, "BLUETOOTH_CONNECT is the Android 12+ permission — older targets used BLUETOOTH", true),
	permRule("bluetooth-scan",
		[]string{"android.permission.BLUETOOTH_SCAN"},
		"BLUETOOTH_SCAN",
		[]permPattern{
			permPat(`(?i)\bbluetoothlescanner\b`, "BluetoothLeScanner"),
			permPat(`getBluetoothLeScanner\s*\(`, "getBluetoothLeScanner()"),
		}, false, "", true),
	permRule("wifi-scan",
		[]string{"android.permission.ACCESS_FINE_LOCATION", "android.permission.ACCESS_COARSE_LOCATION"},
		"ACCESS_FINE_LOCATION or ACCESS_COARSE_LOCATION",
		[]permPattern{
			// A wifi scan reveals nearby access points, so it
			// needs a location permission — not a wifi one.
			permPat(`getScanResults\s*\(`, "getScanResults()"),
			permPat(`\.scanResults\b`, "WifiManager.scanResults"),
		}, false, "wifi scan results need a location permission, not a wifi permission", true),
	permRule("wifi-state",
		[]string{"android.permission.ACCESS_WIFI_STATE"},
		"ACCESS_WIFI_STATE",
		[]permPattern{
			permPat(`getConnectionInfo\s*\(`, "getConnectionInfo()"),
			permPat(`getDhcpInfo\s*\(`, "getDhcpInfo()"),
			permPat(`isWifiEnabled\s*\(`, "isWifiEnabled()"),
			permPat(`getWifiState\s*\(`, "getWifiState()"),
			permPat(`\.connectionInfo\b`, "WifiManager.connectionInfo"),
		}, false, "", false),
	permRule("wifi-change",
		[]string{"android.permission.CHANGE_WIFI_STATE"},
		"CHANGE_WIFI_STATE",
		[]permPattern{
			permPat(`setWifiEnabled\s*\(`, "setWifiEnabled()"),
		}, false, "", false),
	permRule("sms",
		[]string{"android.permission.SEND_SMS"},
		"SEND_SMS",
		[]permPattern{
			permPat(`sendTextMessage\s*\(`, "sendTextMessage()"),
			permPat(`sendMultipartTextMessage\s*\(`, "sendMultipartTextMessage()"),
			permPat(`sendDataMessage\s*\(`, "sendDataMessage()"),
		}, false, "", true),
	permRule("internet",
		[]string{"android.permission.INTERNET"},
		"INTERNET",
		[]permPattern{
			permPat(`\bHttpURLConnection\b`, "HttpURLConnection"),
			permPat(`\bSocket\s*\(`, "Socket()"),
			permPat(`\bServerSocket\s*\(`, "ServerSocket()"),
			permPat(`openConnection\s*\(`, "openConnection()"),
			permPat(`\bOkHttpClient\b`, "OkHttpClient"),
			permPat(`\bRetrofit\b`, "Retrofit"),
			permPat(`loadUrl\s*\(`, "loadUrl()"),
		}, false, "", false),
	permRule("network-state",
		[]string{"android.permission.ACCESS_NETWORK_STATE"},
		"ACCESS_NETWORK_STATE",
		[]permPattern{
			permPat(`\bConnectivityManager\b`, "ConnectivityManager"),
			permPat(`getActiveNetworkInfo\s*\(`, "getActiveNetworkInfo()"),
			permPat(`getActiveNetwork\s*\(`, "getActiveNetwork()"),
			permPat(`getAllNetworks\s*\(`, "getAllNetworks()"),
		}, false, "", false),
	permRule("notify",
		[]string{"android.permission.POST_NOTIFICATIONS"},
		"POST_NOTIFICATIONS",
		[]permPattern{
			// .notify() is also Object.notify(): only a notify
			// call on a line that mentions notifications counts.
			// Matched with a second pattern (see
			// notifyLineRe below), not by this one alone.
			permPat(`\.notify\s*\(`, "NotificationManager.notify()"),
		}, true, "no crash — on Android 13+ the notification is silently dropped instead", false),
	permRule("call",
		[]string{"android.permission.CALL_PHONE"},
		"CALL_PHONE",
		[]permPattern{
			// ACTION_DIAL deliberately NOT matched: dialing via
			// the dialer app needs no permission, only a direct
			// ACTION_CALL does.
			permPat(`\bACTION_CALL\b`, "Intent.ACTION_CALL"),
		}, false, "", true),
	permRule("call-log",
		[]string{"android.permission.READ_CALL_LOG"},
		"READ_CALL_LOG",
		[]permPattern{
			permPat(`\bCallLog\.`, "CallLog"),
		}, false, "", true),
	permRule("accounts",
		[]string{"android.permission.GET_ACCOUNTS"},
		"GET_ACCOUNTS",
		[]permPattern{
			permPat(`getAccounts\s*\(`, "getAccounts()"),
			permPat(`getAccountsByType\s*\(`, "getAccountsByType()"),
		}, false, "", true),
	permRule("heart-rate",
		[]string{"android.permission.BODY_SENSORS"},
		"BODY_SENSORS",
		[]permPattern{
			permPat(`\bTYPE_HEART_RATE\b`, "Sensor.TYPE_HEART_RATE"),
		}, false, "", true),
}

// notifyLineRe is the second half of the "notify" rule: a
// .notify() call only counts when the same line mentions a
// notification — a NotificationManager / notification variable,
// or a variable named exactly "notif". A plain Object.notify()
// on a lock (`lock.notify()`) never counts: "notify" itself is
// NOT a match, so the pattern looks for "notification…" (or the
// whole word "notif"), never for the "notif" inside "notify".
var notifyLineRe = regexp.MustCompile(`(?i)(?:\bnotification\w*|\bnotif\b)`)

// permImportLineRe / permPackageLineRe drop import and package lines
// before matching: an `import android.hardware.Camera;` is not a
// camera call, and `import android.location.LocationManager;`
// is not a location request.
var (
	permImportLineRe  = regexp.MustCompile(`^\s*import\s`)
	permPackageLineRe = regexp.MustCompile(`^\s*package\s`)
)

// permNameAttrRe pulls the permission name out of a manifest
// element string (`<uses-permission
// android:name="android.permission.CAMERA" />`), the form
// manifest-declared permissions take before the processor
// reduces them to bare names.
var permNameAttrRe = regexp.MustCompile(`android:name\s*=\s*"([^"]+)"`)

// normalizePermissionName reduces one declared permission to its
// bare full name: a manifest element string yields its
// android:name, a bare short name ("CAMERA") gains the
// android.permission. prefix, anything else is trimmed. "" means
// the entry names no permission and is ignored.
func normalizePermissionName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "<") {
		m := permNameAttrRe.FindStringSubmatch(s)
		if m == nil {
			return ""
		}
		s = strings.TrimSpace(m[1])
	}
	if s == "" {
		return ""
	}
	if !strings.Contains(s, ".") {
		s = permPrefix + s
	}
	return s
}

// declaredPermissions splits the declared permissions from the
// fresh build's component build infos into two sets. The
// unconditional set is what the "permissions" arrays (annotation
// + manifest, merged by the processor) and the
// "permissionConstraints" keys name — the permissions the app
// manifest will carry for every use of the component. The full
// set adds the conditional ("conditionals" -> "permissions" ->
// block name) permissions, which MIT grants only when the block
// is used: they count as declared for the missing direction, but
// never for the unused direction (see the package comment).
func declaredPermissions(infos []utils.ComponentBuildInfo) (unconditional, all map[string]bool) {
	unconditional = make(map[string]bool)
	all = make(map[string]bool)
	add := func(dst map[string]bool, name string) {
		if n := normalizePermissionName(name); n != "" {
			dst[n] = true
		}
	}
	for _, info := range infos {
		for _, p := range info.Permissions {
			add(unconditional, p)
			add(all, p)
		}
		for name := range info.PermissionConstraints {
			add(unconditional, name)
			add(all, name)
		}
		if cond, ok := info.Conditionals["permissions"]; ok {
			for _, raw := range cond {
				var perms []string
				if json.Unmarshal(raw, &perms) != nil {
					continue
				}
				for _, p := range perms {
					add(all, p)
				}
			}
		}
	}
	return unconditional, all
}

// sanitizeSource blanks out everything in one source file that
// is not code — line and block comments, double-quoted and
// triple-quoted (Kotlin raw) strings, Xtend multi-line rich
// strings (”'...”'), and single-quoted char literals / Xtend
// strings — replacing each blanked character with a space and
// keeping every newline, so line numbers in the sanitized text are
// the source's line numbers. A scanner state machine, not regexes:
// a "//" inside a string ("http://…") must not start a comment,
// and a quote inside a comment must not start a string.
//
// An Xtend rich string is blanked whole, including any «...»
// interpolation expressions inside it: those expressions are real
// code, but tracking them needs nesting-aware parsing (an
// expression can hold strings of its own), and the audit would
// rather miss a call there than warn about template text — a false
// negative, not a false warning.
func sanitizeSource(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	const (
		stCode = iota
		stLineComment
		stBlockComment
		stString
		stChar
		stRawString
		stXtendString
	)
	state := stCode
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch state {
		case stCode:
			switch {
			case c == '/' && i+1 < len(src) && src[i+1] == '/':
				state = stLineComment
				b.WriteString("  ")
				i++
			case c == '/' && i+1 < len(src) && src[i+1] == '*':
				state = stBlockComment
				b.WriteString("  ")
				i++
			case c == '"':
				if i+2 < len(src) && src[i+1] == '"' && src[i+2] == '"' {
					state = stRawString
					b.WriteString(`"""`)
					i += 2
				} else {
					state = stString
					b.WriteByte(' ')
				}
			case c == '\'':
				// An Xtend rich string ('''...''') is a
				// multi-line template: without its own state
				// the three quotes read as char-literal
				// open/close/open, the state ends at the first
				// newline, and every later line of the
				// template is scanned as code — so an API name
				// mentioned as plain text warns as a real
				// call. A lone ' is a char literal / Xtend
				// string as before.
				if i+2 < len(src) && src[i+1] == '\'' && src[i+2] == '\'' {
					state = stXtendString
					b.WriteString("   ")
					i += 2
				} else {
					state = stChar
					b.WriteByte(' ')
				}
			default:
				b.WriteByte(c)
			}
		case stLineComment:
			if c == '\n' {
				state = stCode
				b.WriteByte(c)
			} else {
				b.WriteByte(' ')
			}
		case stBlockComment:
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				state = stCode
				b.WriteString("  ")
				i++
			} else if c == '\n' {
				b.WriteByte(c)
			} else {
				b.WriteByte(' ')
			}
		case stString:
			switch {
			case c == '\\' && i+1 < len(src):
				b.WriteString("  ")
				i++
			case c == '"':
				state = stCode
				b.WriteByte(' ')
			case c == '\n':
				// An unterminated string ends at the line: the
				// next line is code again, not string contents.
				state = stCode
				b.WriteByte(c)
			default:
				b.WriteByte(' ')
			}
		case stChar:
			switch {
			case c == '\\' && i+1 < len(src):
				b.WriteString("  ")
				i++
			case c == '\'':
				state = stCode
				b.WriteByte(' ')
			case c == '\n':
				state = stCode
				b.WriteByte(c)
			default:
				b.WriteByte(' ')
			}
		case stRawString:
			if c == '"' && i+2 < len(src) && src[i+1] == '"' && src[i+2] == '"' {
				state = stCode
				b.WriteString(`"""`)
				i += 2
			} else if c == '\n' {
				b.WriteByte(c)
			} else {
				b.WriteByte(' ')
			}
		case stXtendString:
			// Xtend '''...''' rich string: blank everything
			// to the closing ''', newlines included in the
			// count (a template is usually multi-line).
			// An escaped quote (\') never closes it, and a
			// backslash at end of line never swallows the
			// newline — either would shift every later line
			// number.
			switch {
			case c == '\\' && i+1 < len(src) && src[i+1] != '\n':
				b.WriteString("  ")
				i++
			case c == '\'' && i+2 < len(src) && src[i+1] == '\'' && src[i+2] == '\'':
				state = stCode
				b.WriteString("   ")
				i += 2
			case c == '\n':
				b.WriteByte(c)
			default:
				b.WriteByte(' ')
			}
		}
	}
	return b.String()
}

// permissionCall is one matched call-site: the rule it matched,
// the label naming the call, and where it is. File is the
// src/-relative display path ("src/com/example/Foo.java"), Line
// is 1-based, Text is the trimmed original source line,
// truncated — the sanitized line would show blanked-out string
// arguments, which reads worse.
type permissionCall struct {
	rule  *permissionRule
	label string
	file  string
	line  int
	text  string
}

// scanPermissionCalls finds every mapped call-site in one source
// file. At most one call per rule per line: a line matching two
// patterns of the same rule is one call-site, named by the first
// matching pattern. Import and package lines never match.
func scanPermissionCalls(file, content string) []permissionCall {
	sanitized := sanitizeSource(content)
	cleanLines := strings.Split(sanitized, "\n")
	origLines := strings.Split(content, "\n")
	var calls []permissionCall
	for i, line := range cleanLines {
		if permImportLineRe.MatchString(line) || permPackageLineRe.MatchString(line) {
			continue
		}
		for ri := range permissionRules {
			rule := &permissionRules[ri]
			for _, pat := range rule.patterns {
				if !pat.re.MatchString(line) {
					continue
				}
				if rule.id == "notify" && !notifyLineRe.MatchString(line) {
					continue
				}
				text := ""
				if i < len(origLines) {
					text = strings.TrimSpace(origLines[i])
					if len([]rune(text)) > 100 {
						text = string([]rune(text)[:97]) + "..."
					}
				}
				calls = append(calls, permissionCall{
					rule:  rule,
					label: pat.label,
					file:  file,
					line:  i + 1,
					text:  text,
				})
				break
			}
		}
	}
	return calls
}

// permissionMissing is one rule whose calls need a permission
// nobody declared: the rule, its first call-site, and how many
// more call-sites of the same rule exist.
type permissionMissing struct {
	rule  *permissionRule
	first permissionCall
	extra int
}

// permissionAuditResult is the outcome of the audit: the missing
// permissions (grouped by rule, first evidence kept) and the
// declared-but-unused permissions (full names, sorted).
type permissionAuditResult struct {
	missing []permissionMissing
	unused  []string
}

// auditableUnusedPermissions is the set the unused direction may
// ever flag: the Needs of the rules marked unusedWarn. A
// permission no such rule needs — INTERNET, ACCESS_NETWORK_STATE,
// the wifi-state permissions, POST_NOTIFICATIONS, the storage
// group, FOREGROUND_SERVICE, RECEIVE_SMS, anything custom — is
// never flagged as unused, because a library or a manifest
// component can need it without any call-site in the extension's
// own source.
func auditableUnusedPermissions() map[string]bool {
	out := make(map[string]bool)
	for i := range permissionRules {
		if !permissionRules[i].unusedWarn {
			continue
		}
		for _, p := range permissionRules[i].needs {
			out[p] = true
		}
	}
	return out
}

// auditPermissions runs the audit over the extension's own
// sources (display path -> contents, e.g. "src/com/example/
// Foo.java") against the declared sets from declaredPermissions.
// declaredAll is used for the missing direction (conditional
// permissions count as declared there); declaredUnconditional
// for the unused direction. Missing is grouped by rule in table
// order, first evidence kept; unused is sorted by permission
// name. An empty result means silence.
func auditPermissions(sources map[string]string, declaredAll, declaredUnconditional map[string]bool) permissionAuditResult {
	var res permissionAuditResult
	paths := make([]string, 0, len(sources))
	for p := range sources {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	used := make(map[string]bool)
	byRule := make(map[string][]permissionCall)
	for _, p := range paths {
		for _, call := range scanPermissionCalls(p, sources[p]) {
			byRule[call.rule.id] = append(byRule[call.rule.id], call)
		}
	}
	for i := range permissionRules {
		rule := &permissionRules[i]
		calls, ok := byRule[rule.id]
		if !ok {
			continue
		}
		for _, p := range rule.needs {
			used[p] = true
		}
		declared := false
		for _, p := range rule.needs {
			if declaredAll[p] {
				declared = true
				break
			}
		}
		if !declared {
			res.missing = append(res.missing, permissionMissing{
				rule:  rule,
				first: calls[0],
				extra: len(calls) - 1,
			})
		}
	}
	auditable := auditableUnusedPermissions()
	for p := range declaredUnconditional {
		if !auditable[p] || used[p] {
			continue
		}
		res.unused = append(res.unused, p)
	}
	sort.Strings(res.unused)
	return res
}

// ruleCallLabels joins a rule's pattern labels the way the unused
// warning prints them: "Camera.open(), openCamera(), CameraDevice
// or android.hardware.Camera".
func ruleCallLabels(rule *permissionRule) string {
	labels := make([]string, 0, len(rule.patterns))
	for _, pat := range rule.patterns {
		labels = append(labels, pat.label)
	}
	if len(labels) == 0 {
		return "matching call"
	}
	if len(labels) == 1 {
		return labels[0]
	}
	return strings.Join(labels[:len(labels)-1], ", ") + " or " + labels[len(labels)-1]
}

// ruleForPermission finds the (first) unused-auditable rule whose
// Needs include the permission, for the unused warning's "no …
// call found" text.
func ruleForPermission(perm string) *permissionRule {
	for i := range permissionRules {
		if !permissionRules[i].unusedWarn {
			continue
		}
		for _, p := range permissionRules[i].needs {
			if p == perm {
				return &permissionRules[i]
			}
		}
	}
	return nil
}

// permissionMissingWarningText renders the missing-permissions
// block: one heading naming the count and the fix, then one line
// per rule — the permission(s), the exact call found, and the
// source file + line. "" when nothing is missing.
func permissionMissingWarningText(missing []permissionMissing) string {
	if len(missing) == 0 {
		return ""
	}
	var b strings.Builder
	if len(missing) == 1 {
		b.WriteString("MISSING PERMISSIONS: 1 API call needs a permission that is not declared — at runtime the block throws a SecurityException when it runs. Add the permission to @UsesPermissions (or src/AndroidManifest.xml) and rebuild:\n")
	} else {
		fmt.Fprintf(&b, "MISSING PERMISSIONS: %d API calls need permissions that are not declared — at runtime the block throws a SecurityException when it runs. Add the permission to @UsesPermissions (or src/AndroidManifest.xml) and rebuild:\n", len(missing))
	}
	for _, m := range missing {
		verb := "needs"
		if m.rule.possibly {
			verb = "possibly needs"
		}
		extra := ""
		if m.extra == 1 {
			extra = " (+1 more call site)"
		} else if m.extra > 1 {
			extra = fmt.Sprintf(" (+%d more call sites)", m.extra)
		}
		note := ""
		if m.rule.note != "" {
			note = " (" + m.rule.note + ")"
		}
		fmt.Fprintf(&b, "  - android.permission.%s %s: %s in %s:%d%s — %s%s\n",
			m.rule.needsLabel, verb, m.first.label, m.first.file, m.first.line, extra, m.first.text, note)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// permissionUnusedWarningText renders the unused-permissions
// block: one heading naming the count and the caveat — the audit
// only reads the extension's own source, so a permission a
// library needs is flagged here too — then one line per
// permission, naming the call that would justify it. "" when
// nothing is unused.
func permissionUnusedWarningText(unused []string) string {
	if len(unused) == 0 {
		return ""
	}
	var b strings.Builder
	if len(unused) == 1 {
		b.WriteString("UNUSED PERMISSIONS: 1 declared permission has no matching API call in the extension's own source — remove it unless a library needs it. The audit only reads the extension's own source, so a permission used only by a library is flagged here too; only permissions this audit maps to an API call are ever listed:\n")
	} else {
		fmt.Fprintf(&b, "UNUSED PERMISSIONS: %d declared permissions have no matching API call in the extension's own source — remove them unless a library needs them. The audit only reads the extension's own source, so a permission used only by a library is flagged here too; only permissions this audit maps to an API call are ever listed:\n", len(unused))
	}
	for _, p := range unused {
		short := strings.TrimPrefix(p, permPrefix)
		if rule := ruleForPermission(p); rule != nil {
			fmt.Fprintf(&b, "  - %s (no %s call found)\n", short, ruleCallLabels(rule))
		} else {
			fmt.Fprintf(&b, "  - %s (no matching API call found)\n", short)
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// runPermissionAudit runs the audit on the fresh build: declared
// permissions from the build infos the processor just wrote
// (readBuildInfos), API calls from the extension's own sources
// under src/. It never fails the build: an unreadable build-info
// file or source tree is a debug line, because the build itself
// already succeeded and the audit is advisory.
func (bc *BuildCommand) runPermissionAudit() {
	infos, err := bc.readBuildInfos()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("permission audit skipped: %v", err))
		return
	}
	if len(infos) == 0 {
		bc.lgr.Dbg("permission audit skipped: no component build infos")
		return
	}
	javaFiles, ktFiles, _, xtendFiles, err := listSourceFiles(bc.fs.SrcDir())
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("permission audit skipped: %v", err))
		return
	}
	files := append(append(append([]string{}, javaFiles...), ktFiles...), xtendFiles...)
	sort.Strings(files)
	sources := make(map[string]string, len(files))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			bc.lgr.Dbg(fmt.Sprintf("permission audit skipped unreadable source %s: %v", f, err))
			continue
		}
		rel, err := filepath.Rel(bc.fs.SrcDir(), f)
		if err != nil {
			rel = filepath.Base(f)
		}
		sources["src/"+filepath.ToSlash(rel)] = string(data)
	}
	declaredUnconditional, declaredAll := declaredPermissions(infos)
	res := auditPermissions(sources, declaredAll, declaredUnconditional)
	if warn := permissionMissingWarningText(res.missing); warn != "" {
		bc.lgr.Warn(warn)
	}
	if warn := permissionUnusedWarningText(res.unused); warn != "" {
		bc.lgr.Warn(warn)
	}
}
