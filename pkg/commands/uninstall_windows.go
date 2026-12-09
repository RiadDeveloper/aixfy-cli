//go:build windows

package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"aixfy/pkg/services"
)

// The Win32 constants below are stable ABI values; the stdlib
// syscall package does not export them, and defining them here
// avoids pulling in golang.org/x/sys as a direct dependency.
const (
	hkeyCurrentUser       = 0x80000001
	keyRead               = 0x20019
	keySetValue           = 0x0002
	regSZ                 = 1
	regExpandSZ           = 2
	hwndBroadcast         = 0xFFFF
	wmSettingchange       = 0x001A
	smtoAbortifhung       = 0x0002
	detachedProcess       = 0x00000008
	createNewProcessGroup = 0x00000200
	// createNoWindow runs a console application with no console
	// window at all (Win32 CREATE_NO_WINDOW). DETACHED_PROCESS
	// alone only detaches the child from the parent's console —
	// it does not promise that no window is ever created — and
	// under Windows Terminal as the default terminal app a
	// detached cmd.exe can still flash a console window on every
	// spawn. The self-delete helper gets both flags, so it runs
	// fully hidden: one spawn, no window, no flash, and the
	// retry loop stays inside the single batch file instead of
	// re-spawning a terminal per attempt.
	createNoWindow = 0x08000000
)

var (
	advapi32                = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW       = advapi32.NewProc("RegOpenKeyExW")
	procRegQueryValueExW    = advapi32.NewProc("RegQueryValueExW")
	procRegSetValueExW      = advapi32.NewProc("RegSetValueExW")
	procRegCloseKey         = advapi32.NewProc("RegCloseKey")
	user32                  = syscall.NewLazyDLL("user32.dll")
	procSendMessageTimeoutW = user32.NewProc("SendMessageTimeoutW")
)

// removeInstallDirFromPath drops the install root from the USER
// Path (HKCU\Environment — never the machine PATH, no admin),
// the same entry install.ps1 appends. A missing value, or an
// entry that is not there, is a no-op, not an error.
//
// It also strips the shell rc PATH lines install.sh writes under
// Git Bash (~/.bashrc, ~/.bash_profile, ~/.zshrc, fish's
// config.fish, plus the ZDOTDIR .zshrc — see uninstallRcFiles):
// the registry Path is not the whole story on Windows, and those
// lines were never cleaned here before.
func removeInstallDirFromPath(installRoot string) error {
	// C1-L7: one unreadable rc file must not abort the rest of the
	// PATH cleanup — per-file errors are collected and the
	// registry Path cleanup below still runs; the joined error
	// is returned at the end.
	var errs []error
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, rc := range uninstallRcFiles(home) {
			if err := stripInstallerPathLines(rc, installRoot); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", rc, err))
			}
		}
	}
	subKey, err := syscall.UTF16PtrFromString(`Environment`)
	if err != nil {
		errs = append(errs, err)
		return errors.Join(errs...)
	}
	valueName, err := syscall.UTF16PtrFromString("Path")
	if err != nil {
		errs = append(errs, err)
		return errors.Join(errs...)
	}
	var hKey syscall.Handle
	ret, _, _ := procRegOpenKeyExW.Call(
		uintptr(hkeyCurrentUser),
		uintptr(unsafe.Pointer(subKey)),
		0,
		uintptr(keyRead|keySetValue),
		uintptr(unsafe.Pointer(&hKey)),
	)
	if ret != 0 {
		// No Environment key at all: nothing to remove.
		return errors.Join(errs...)
	}
	defer procRegCloseKey.Call(uintptr(hKey))

	var valueType uint32
	var size uint32
	ret, _, _ = procRegQueryValueExW.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valueName)),
		0,
		uintptr(unsafe.Pointer(&valueType)),
		0,
		uintptr(unsafe.Pointer(&size)),
	)
	if ret != 0 {
		// No Path value: nothing to remove.
		return errors.Join(errs...)
	}
	if valueType != regSZ && valueType != regExpandSZ {
		errs = append(errs, fmt.Errorf("user Path has unexpected type %d, leaving it alone", valueType))
		return errors.Join(errs...)
	}
	buf := make([]uint16, size/2+1)
	ret, _, _ = procRegQueryValueExW.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valueName)),
		0,
		uintptr(unsafe.Pointer(&valueType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if ret != 0 {
		errs = append(errs, fmt.Errorf("could not read user Path (error %d)", ret))
		return errors.Join(errs...)
	}
	oldPath := syscall.UTF16ToString(buf)
	newPath := filterPathSegments(oldPath, installRoot)
	if newPath == oldPath {
		return errors.Join(errs...)
	}
	utf16, err := syscall.UTF16FromString(newPath)
	if err != nil {
		errs = append(errs, err)
		return errors.Join(errs...)
	}
	ret, _, _ = procRegSetValueExW.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valueName)),
		0,
		uintptr(valueType),
		uintptr(unsafe.Pointer(&utf16[0])),
		uintptr(len(utf16)*2),
	)
	if ret != 0 {
		errs = append(errs, fmt.Errorf("could not update user Path (error %d)", ret))
		return errors.Join(errs...)
	}
	// Best effort: tell open windows the environment changed, the
	// way install.ps1 does. New terminals read the registry fresh
	// either way, so a failed broadcast is not an error.
	broadcastEnvironmentChange()
	return errors.Join(errs...)
}

func broadcastEnvironmentChange() {
	msg, err := syscall.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	var result uintptr
	procSendMessageTimeoutW.Call(
		uintptr(hwndBroadcast),
		uintptr(wmSettingchange),
		0,
		uintptr(unsafe.Pointer(msg)),
		uintptr(smtoAbortifhung),
		5000,
		uintptr(unsafe.Pointer(&result)),
	)
}

// removeInstallRoot deletes every entry of the install root
// except the running binary — Windows cannot delete a running
// exe — and schedules a detached helper that deletes the binary
// and the (then empty) root after this process exits. Every entry
// is attempted even when an earlier one fails: a single locked
// entry (AV scan, open editor, concurrent build) must not stop
// the rest, and must not stop the helper — the helper's rmdir /s
// /q was designed exactly for locked files and retries them.
// It reports (selfDeleteScheduled, err): scheduled is true when
// the helper was spawned, meaning the root is NOT gone yet; err
// joins the entries that could not be removed here (the helper
// retries those) plus, when the helper itself could not be
// scheduled, that failure — in which case scheduled is false and
// the entries really are leftovers.
func removeInstallRoot(installRoot, exePath string) (bool, error) {
	entries, err := os.ReadDir(installRoot)
	if err != nil {
		return false, err
	}
	exeName := filepath.Base(exePath)
	var errs []error
	for _, e := range entries {
		if strings.EqualFold(e.Name(), exeName) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(installRoot, e.Name())); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), err))
		}
	}
	if err := scheduleSelfDelete(exePath, installRoot); err != nil {
		errs = append(errs, err)
		return false, errors.Join(errs...)
	}
	if len(errs) > 0 {
		return true, errors.Join(errs...)
	}
	return true, nil
}

// writeBatchFile writes content (a CRLF batch script) to a fresh
// temp .bat file and returns its path. The file is the caller's
// to delete: the self-delete helper deletes itself as its last
// act, and the Gradle-stop path removes its wrapper only if it
// ever writes one (it passes paths by environment instead — see
// gradleStopCmdLine).
func writeBatchFile(content string) (string, error) {
	f, err := os.CreateTemp("", "aixfy-*.bat")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// selfDeleteCmd builds the detached cmd that deletes the running
// binary and the install root after this process exits (see
// selfDeleteScript). The helper itself is a batch FILE, not a
// cmd /C string — a literal % or ( ) in the install/profile path
// cannot survive on a /C line (M-2, B-F2), while in the file %%
// collapses to % and no path ever sits inside a (...) block.
// The script's own path reaches cmd through the
// %AIXFY_SELF_DELETE_SCRIPT% environment variable (the
// gradleStopCmdLine pattern), never as a literal on the /C line
// at all: when 8.3 name creation is disabled on the volume (the
// default on modern Windows system drives), GetShortPathName
// returns the long path unchanged, and a %NAME% pair in a long
// %TEMP% path would expand on the /C line (C1-L8). An env-var
// expansion is expanded once by cmd's percent phase and never
// re-scanned, so a % (or parens, & or ^) inside the path can
// never pair up — the same reason gradleStopCmdLine passes its
// paths by environment. A double quote in the script path is
// refused — it would toggle the quoting after expansion — and
// NTFS forbids " in a name anyway.
//
// The command line is passed verbatim through SysProcAttr.CmdLine
// — and it must be: exec.Command("cmd", "/C", cmdLine) re-quotes
// the argument with EscapeArg, which turns each inner " into \"
// — and cmd.exe has no backslash escape, so it reads the
// backslash as a literal and the quote as a toggle, mangling
// every quoted path. That was the real cause of the CI run
// 46821197289 failures: the helper ran with mangled paths,
// `if not exist` on them was trivially true, and it exited 0 on
// the first attempt having deleted nothing — while the root
// survived the 30 s wait. The os/exec docs name cmd.exe as
// exactly the case for SysProcAttr.CmdLine ("you can do the
// quoting yourself and provide the full command line in
// SysProcAttr.CmdLine, leaving Args empty"); when CmdLine is
// non-empty CreateProcess uses it verbatim instead of building
// one from argv. It returns the cmd and the script path: the
// script must NOT be deleted by the caller on success (the
// helper deletes itself), only when the spawn itself fails —
// see scheduleSelfDelete.
//
// The helper's diagnostics log sits in %TEMP% next to the script
// (see selfDeleteLogPath), not inside the install root: the root
// can go while a system-wide exe outside it survives, and a log
// inside the root would be deleted with it — the only evidence,
// gone (C1-M2). A stale log from an earlier failed run is
// removed here, before the spawn, so a log Run later reads was
// written by this run's helper and never misattributed.
func selfDeleteCmd(exePath, installRoot string) (*exec.Cmd, string, error) {
	logPath := selfDeleteLogPath()
	_ = os.Remove(logPath)
	script, err := selfDeleteScript(exePath, installRoot, logPath, os.Getpid())
	if err != nil {
		return nil, "", err
	}
	scriptPath, err := writeBatchFile(script)
	if err != nil {
		return nil, "", err
	}
	if strings.Contains(scriptPath, `"`) {
		os.Remove(scriptPath)
		return nil, "", fmt.Errorf("self-delete script path %q contains a double quote, which cannot be passed to cmd.exe", scriptPath)
	}
	cmd := exec.Command("cmd", "/C")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       "cmd /C " + selfDeleteCmdLine(),
		CreationFlags: detachedProcess | createNewProcessGroup | createNoWindow,
	}
	cmd.Env = append(os.Environ(), selfDeleteEnvScript+"="+scriptPath)
	return cmd, scriptPath, nil
}

// selfDeleteEnvScript is the environment variable that carries the
// self-delete helper's script path into cmd.exe (see
// selfDeleteCmd).
const selfDeleteEnvScript = "AIXFY_SELF_DELETE_SCRIPT"

// selfDeleteCmdLine is the exact command line scheduleSelfDelete
// hands to cmd.exe: the helper's script path arrives through
// %AIXFY_SELF_DELETE_SCRIPT%, never as a literal on the line.
// The line is wrapped in an extra pair of quotes because cmd /C
// strips the first and last quote of a /C string that starts with
// one; after that strip the line reads
// "%AIXFY_SELF_DELETE_SCRIPT%". No `call`: it would re-parse the
// line a second time and re-pair the %s the expansion just
// inserted — and no call is needed for the exit code either,
// since cmd /C exits with the batch file's code directly.
func selfDeleteCmdLine() string {
	return `""%` + selfDeleteEnvScript + `%""`
}

// scheduleSelfDelete spawns a detached cmd that waits for this
// process (its parent PID) to actually exit — the helper's batch
// polls tasklist on the PID, it never trusts a fixed sleep —
// then deletes the running binary and the install root, retrying
// for a while — see selfDeleteScript. Detached and windowless
// (DETACHED_PROCESS + CREATE_NO_WINDOW, see createNoWindow), so
// it outlives this process and shows no window at all. The
// script file is removed here only when the spawn itself fails;
// on success the helper deletes it.
func scheduleSelfDelete(exePath, installRoot string) error {
	cmd, scriptPath, err := selfDeleteCmd(exePath, installRoot)
	if err != nil {
		return fmt.Errorf("could not schedule removal of the running binary %s: %v — delete %s by hand after this exits", exePath, err, exePath)
	}
	if err := cmd.Start(); err != nil {
		os.Remove(scriptPath)
		return fmt.Errorf("could not schedule removal of the running binary %s: %v — delete %s by hand after this exits", exePath, err, exePath)
	}
	return nil
}

// gradleStopEnvScript and gradleStopEnvHome are the environment
// variables that carry the literal gradle.bat path and Gradle
// home into cmd.exe for a --stop (see gradleStopCmdLine).
const (
	gradleStopEnvScript = "AIXFY_STOP_SCRIPT"
	gradleStopEnvHome   = "AIXFY_STOP_HOME"
)

// gradleStopCmdLine builds the exact command line runGradleStop
// hands to cmd.exe. The script and Gradle home are NOT literals
// on the line: they arrive through %AIXFY_STOP_SCRIPT% /
// %AIXFY_STOP_HOME%, expanded once by cmd's percent phase — so a
// % (or parens, & or ^) inside either path is never re-scanned
// and can never pair with another % the way two literal paths on
// one line do (M-2: with literal paths a profile like
// C:\Users\R%26D\... appears twice and the two %s pair into one
// bogus variable name, mangling both). The line is wrapped in an
// extra pair of quotes because cmd /C strips the first and last
// quote of a /C string that starts with one (HELP CMD, rule 2);
// after that strip the line reads `"%AIXFY_STOP_SCRIPT%"
// --gradle-user-home "%AIXFY_STOP_HOME%" --stop`. There is no
// `call`: call would re-parse the line a second time and re-pair
// the %s the expansion just inserted — and no call is needed for
// the exit code either, since gradle.bat ends with
// `"%COMSPEC%" /c exit %ERRORLEVEL%` and cmd /C exits with the
// batch file's code directly.
func gradleStopCmdLine() string {
	return `""%` + gradleStopEnvScript + `%" --gradle-user-home "%` + gradleStopEnvHome + `%" --stop"`
}

// gradleStopCmd builds the cmd that runs one Gradle
// distribution's --stop (see gradleStopCmdLine). Same verbatim
// SysProcAttr.CmdLine as selfDeleteCmd, for the same reason:
// exec.Command("cmd", "/C", cmdLine) would re-quote the
// hand-built line and mangle the quoted paths, so the
// daemon-stop silently did nothing on Windows — the a0f37c9
// daemon-stop fix was likely broken in production there too.
// The script and Gradle home are appended to env as
// AIXFY_STOP_SCRIPT / AIXFY_STOP_HOME (see gradleStopCmdLine); a
// double quote in either path is refused — it would toggle the
// quoting after expansion — and NTFS forbids " in a name anyway.
func gradleStopCmd(ctx context.Context, script, gradleHome string, env []string) (*exec.Cmd, error) {
	if strings.Contains(script, `"`) || strings.Contains(gradleHome, `"`) {
		return nil, fmt.Errorf("Gradle path %q contains a double quote, which cannot be passed to cmd.exe", script)
	}
	cmd := exec.CommandContext(ctx, "cmd", "/C")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: "cmd /C " + gradleStopCmdLine()}
	cmd.Env = append(append([]string{}, env...), gradleStopEnvScript+"="+script, gradleStopEnvHome+"="+gradleHome)
	return cmd, nil
}

// lockedBuffer is a bytes.Buffer safe for concurrent writes: both
// the stdout and stderr copy goroutines write into the same
// buffer, the way CombinedOutput does.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Bytes()
}

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	procOpenProcess              = kernel32.NewProc("OpenProcess")
	procCloseHandle              = kernel32.NewProc("CloseHandle")
)

const (
	jobObjectInfoClassExtendedLimit = 9
	jobObjectLimitKillOnJobClose    = 0x2000
	// Access rights OpenProcess needs for a handle that
	// AssignProcessToJobObject accepts (Win32 docs).
	processTerminate = 0x0001
	processSetQuota  = 0x0100
)

// jobObjectBasicLimitInformation mirrors
// JOBOBJECT_BASIC_LIMIT_INFORMATION (Win32, 64 bytes on 64-bit
// Windows); only LimitFlags is set.
type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	_                       uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	_                       uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

// jobObjectIoCounters mirrors IO_COUNTERS (Win32, 6 x 8 bytes).
type jobObjectIoCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

// jobObjectExtendedLimitInformation mirrors
// JOBOBJECT_EXTENDED_LIMIT_INFORMATION (Win32, 144 bytes on
// 64-bit Windows): the basic limits first, then the I/O counters
// and the four SIZE_T memory fields. Only the embedded
// BasicLimitInformation is set here; the rest stays zero.
type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                jobObjectIoCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// newKillOnCloseJob creates a job object that terminates every
// process in it when its last handle closes
// (JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE). The Gradle JVM is a child
// of the cmd.exe that runs gradle.bat, so killing cmd alone (what
// Go's CommandContext does on timeout) leaves the JVM alive
// holding its locks — B-F4. In the job, the JVM is a member too
// (children inherit job membership unless they break away), so
// closing the job after Wait kills the whole tree.
//
// The flag MUST go through JOBOBJECT_EXTENDED_LIMIT_INFORMATION
// (class 9), not the basic struct: the kernel only accepts
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE via the extended class —
// SetInformationJobObject with the basic class (2) validates
// LimitFlags against JOB_OBJECT_BASIC_LIMIT_VALID_FLAGS (0xFF),
// and 0x2000 fails that check with ERROR_INVALID_PARAMETER
// ("The parameter is incorrect"). The basic-class call looked
// right and passed review, but failed on the first real Windows
// run (CI run 46934620190).
func newKillOnCloseJob() (syscall.Handle, error) {
	r, _, errno := procCreateJobObjectW.Call(0, 0)
	if r == 0 {
		return 0, errno
	}
	job := syscall.Handle(r)
	info := jobObjectExtendedLimitInformation{BasicLimitInformation: jobObjectBasicLimitInformation{LimitFlags: jobObjectLimitKillOnJobClose}}
	r, _, errno = procSetInformationJobObject.Call(uintptr(job), uintptr(jobObjectInfoClassExtendedLimit), uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Sizeof(info)))
	if r == 0 {
		procCloseHandle.Call(uintptr(job))
		return 0, errno
	}
	return job, nil
}

// newKillOnCloseJobFunc is newKillOnCloseJob behind a variable so
// tests can force the job-creation failure path in runGradleStop
// without a Windows kernel that refuses it.
var newKillOnCloseJobFunc = newKillOnCloseJob

// assignProcessToJob puts p in job. Best effort, by design: if
// aixfy itself runs inside a job that forbids nesting, the child
// already exited, or OpenProcess fails, the stop still runs —
// only the tree-kill guarantee is lost. Assignment races the
// child's own spawn of java.exe by a hair (gradle.bat spends its
// first moments on setup before launching java), so a JVM started
// in that window could escape the job; nothing after Start can
// close it, and the stop's timeout still bounds the wait.
func assignProcessToJob(job syscall.Handle, p *os.Process) {
	if p == nil {
		return
	}
	r, _, _ := procOpenProcess.Call(uintptr(processTerminate|processSetQuota), 0, uintptr(p.Pid))
	if r == 0 {
		return
	}
	h := syscall.Handle(r)
	defer procCloseHandle.Call(uintptr(h))
	procAssignProcessToJobObject.Call(uintptr(job), uintptr(h))
}

func closeJobHandle(job syscall.Handle) {
	procCloseHandle.Call(uintptr(job))
}

// runGradleStop runs one extracted Gradle distribution's --stop
// for the given Gradle user home. Windows: gradle.bat runs
// through cmd.exe, and Go's own quoting (syscall.EscapeArg)
// only handles spaces and quotes — a path with % & ^ would be
// expanded or split by cmd — so the script and home reach cmd
// through environment variables (see gradleStopCmdLine) and the
// line is handed to cmd.exe verbatim through
// SysProcAttr.CmdLine (see gradleStopCmd). CombinedOutput cannot
// be used here: the process must be assigned to the
// kill-on-close job between Start and Wait (see
// newKillOnCloseJob), so output is captured into one locked
// buffer instead, with both streams sharing it as
// CombinedOutput does. Closing the job after Wait terminates
// any Gradle JVM the timed-out cmd left behind (B-F4).
func runGradleStop(ctx context.Context, script, gradleHome string, env []string, lgr *services.Logger) ([]byte, error) {
	cmd, err := gradleStopCmd(ctx, script, gradleHome, env)
	if err != nil {
		return nil, err
	}
	var out lockedBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if job, err := newKillOnCloseJobFunc(); err == nil {
		defer closeJobHandle(job)
		assignProcessToJob(job, cmd.Process)
	} else if lgr != nil {
		// Loud, never silent: without the job a timed-out
		// --stop kills only cmd.exe and may leave the Gradle
		// JVM running with the cache locked (B-F4) — the
		// stop still runs, but the tree-kill guarantee is
		// gone, and the user must know.
		lgr.Warn(fmt.Sprintf("Could not create the kill-on-close job object for the Gradle daemon-stop (%v) — a timed-out --stop may leave the Gradle JVM running and the Gradle cache locked; stop the daemons by hand (gradle --stop) before deleting the cache.", err))
	}
	err = cmd.Wait()
	return out.bytes(), err
}
