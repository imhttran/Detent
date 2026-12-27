//go:build linux

package workspace

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	linuxSandboxSpecVersion   = 1
	linuxSandboxNetworkPolicy = "deny_tcp_udp"
	sandboxSpecEnv            = "DETENT_SANDBOX_SPEC"
	sandboxHelperArg          = "__detent_sandbox_exec"
	sandboxHelperExitCode     = 125

	sysLandlockCreateRuleset = 444
	sysLandlockAddRule       = 445
	sysLandlockRestrictSelf  = 446

	landlockCreateRulesetVersion = 1
	landlockRulePathBeneath      = 1

	landlockAccessFSExecute    uint64 = 1 << 0
	landlockAccessFSWriteFile  uint64 = 1 << 1
	landlockAccessFSReadFile   uint64 = 1 << 2
	landlockAccessFSReadDir    uint64 = 1 << 3
	landlockAccessFSRemoveDir  uint64 = 1 << 4
	landlockAccessFSRemoveFile uint64 = 1 << 5
	landlockAccessFSMakeChar   uint64 = 1 << 6
	landlockAccessFSMakeDir    uint64 = 1 << 7
	landlockAccessFSMakeReg    uint64 = 1 << 8
	landlockAccessFSMakeSock   uint64 = 1 << 9
	landlockAccessFSMakeFifo   uint64 = 1 << 10
	landlockAccessFSMakeBlock  uint64 = 1 << 11
	landlockAccessFSMakeSym    uint64 = 1 << 12
	landlockAccessFSRefer      uint64 = 1 << 13
	landlockAccessFSTruncate   uint64 = 1 << 14
	landlockAccessFSIoctlDev   uint64 = 1 << 15

	landlockAccessNetBindTCP    uint64 = 1 << 0
	landlockAccessNetConnectTCP uint64 = 1 << 1

	prSetNoNewPrivs   = 38
	prSetSeccomp      = 22
	seccompModeFilter = 2

	oPathFlag = 0x200000
)

type linuxSandboxSpec struct {
	Version   int      `json:"version"`
	Network   string   `json:"network"`
	ReadOnly  []string `json:"read_only"`
	ReadWrite []string `json:"read_write"`
	Devices   []string `json:"devices"`
}

func sandboxBackendID() string { return "linux-landlock-v1-" + runtime.GOARCH }

func linuxReadOnlyPaths() []string {
	return []string{
		"/usr",
		"/bin",
		"/sbin",
		"/lib",
		"/lib32",
		"/lib64",
		"/libx32",
		"/etc",
		"/opt",
		"/sys",
		"/proc/cpuinfo",
		"/proc/meminfo",
		"/proc/stat",
		"/proc/version",
		"/proc/filesystems",
		"/proc/sys",
		"/proc/self",
	}
}

func linuxDevicePaths() []string {
	return []string{
		"/dev/null",
		"/dev/zero",
		"/dev/full",
		"/dev/random",
		"/dev/urandom",
		"/dev/tty",
	}
}

func sandboxProfileFor(workspaceDir, cacheDir, tempDir string) string {
	spec := linuxSandboxSpec{
		Version:   linuxSandboxSpecVersion,
		Network:   linuxSandboxNetworkPolicy,
		ReadOnly:  linuxReadOnlyPaths(),
		ReadWrite: []string{canonicalPath(workspaceDir), canonicalPath(cacheDir), canonicalPath(tempDir)},
		Devices:   linuxDevicePaths(),
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return ""
	}
	return string(data)
}

func sandboxWrappedCommand(profile string, env []string, name string, args ...string) (Command, error) {
	if strings.TrimSpace(profile) == "" {
		return Command{}, fmt.Errorf("linux verification sandbox profile is empty")
	}
	exe, err := os.Executable()
	if err != nil {
		return Command{}, fmt.Errorf("linux verification sandbox helper: resolve executable: %w", err)
	}
	cmdArgs := make([]string, 0, len(args)+2)
	cmdArgs = append(cmdArgs, sandboxHelperArg, name)
	cmdArgs = append(cmdArgs, args...)
	wrappedEnv := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if strings.HasPrefix(entry, sandboxSpecEnv+"=") {
			continue
		}
		wrappedEnv = append(wrappedEnv, entry)
	}
	wrappedEnv = append(wrappedEnv, sandboxSpecEnv+"="+profile)
	return Command{Name: exe, Args: cmdArgs, Env: wrappedEnv}, nil
}

func sandboxCommandParts(cmd Command) (string, string, []string, error) {
	if len(cmd.Args) < 2 || cmd.Args[0] != sandboxHelperArg {
		return "", "", nil, fmt.Errorf("unexpected Linux sandbox command %q %v", cmd.Name, cmd.Args)
	}
	profile := ""
	for _, entry := range cmd.Env {
		if strings.HasPrefix(entry, sandboxSpecEnv+"=") {
			profile = strings.TrimPrefix(entry, sandboxSpecEnv+"=")
			break
		}
	}
	if profile == "" {
		return "", "", nil, fmt.Errorf("Linux sandbox command is missing %s", sandboxSpecEnv)
	}
	return profile, cmd.Args[1], cmd.Args[2:], nil
}

func sandboxSupported() error {
	if _, err := linuxSandboxArch(); err != nil {
		return err
	}
	abi, err := landlockABI()
	if err != nil {
		return fmt.Errorf("linux verification sandbox unavailable: %w", err)
	}
	if abi < 4 {
		return fmt.Errorf("linux verification sandbox unavailable: Landlock ABI %d is too old; Linux 6.7+ with Landlock ABI >= 4 is required for TCP network isolation", abi)
	}
	return nil
}

func landlockABI() (int, error) {
	r1, _, errno := syscall.Syscall(sysLandlockCreateRuleset, 0, 0, landlockCreateRulesetVersion)
	if errno != 0 {
		if errno == syscall.ENOSYS || errno == syscall.EOPNOTSUPP {
			return 0, fmt.Errorf("kernel does not support Landlock (CONFIG_SECURITY_LANDLOCK is required)")
		}
		return 0, fmt.Errorf("query Landlock ABI: %w", errno)
	}
	abi := int(r1)
	if abi < 1 {
		return 0, fmt.Errorf("kernel returned invalid Landlock ABI %d", abi)
	}
	return abi, nil
}

func parseLinuxSandboxSpec(raw string) (linuxSandboxSpec, error) {
	var spec linuxSandboxSpec
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return spec, fmt.Errorf("parse Linux sandbox profile: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return spec, fmt.Errorf("parse Linux sandbox profile: trailing data")
	}
	if spec.Version != linuxSandboxSpecVersion {
		return spec, fmt.Errorf("unsupported Linux sandbox profile version %d", spec.Version)
	}
	if spec.Network != linuxSandboxNetworkPolicy {
		return spec, fmt.Errorf("unsupported Linux sandbox network policy %q", spec.Network)
	}
	if len(spec.ReadWrite) == 0 {
		return spec, fmt.Errorf("Linux sandbox profile has no writable roots")
	}
	validate := func(kind string, paths []string) error {
		for _, p := range paths {
			if p == "" || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) || filepath.Clean(p) != p {
				return fmt.Errorf("Linux sandbox profile %s path %q must be a clean absolute path", kind, p)
			}
		}
		return nil
	}
	if err := validate("read-only", spec.ReadOnly); err != nil {
		return spec, err
	}
	if err := validate("read-write", spec.ReadWrite); err != nil {
		return spec, err
	}
	if err := validate("device", spec.Devices); err != nil {
		return spec, err
	}
	return spec, nil
}

func checkExecutableAllowed(s *Sandbox, path string) error {
	spec, err := parseLinuxSandboxSpec(s.Profile)
	if err != nil {
		return err
	}
	target := canonicalPath(path)
	roots := append(append([]string{}, spec.ReadWrite...), spec.ReadOnly...)
	for _, root := range roots {
		if strings.HasPrefix(root, "/proc") {
			continue
		}
		resolved := root
		if r, err := filepath.EvalSymlinks(root); err == nil {
			resolved = r
		}
		if target == resolved || strings.HasPrefix(target, strings.TrimSuffix(resolved, "/")+"/") {
			return nil
		}
	}
	return fmt.Errorf("executable %s is outside the Linux sandbox readable roots; install toolchains under /usr, /opt, /usr/local, or the workspace/cache directories", path)
}

func unsupportedLocationHint(string) string { return "" }

func sharedTempProbePath() string { return "/tmp" }

// init intercepts the re-executed helper process before test or CLI main
// starts, applies the Linux sandbox restrictions, and replaces itself with the
// target command.
func init() {
	spec, ok := os.LookupEnv(sandboxSpecEnv)
	if !ok || len(os.Args) < 2 || os.Args[1] != sandboxHelperArg {
		return
	}
	if err := runLinuxSandboxHelper(spec, os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "detent sandbox helper: %v\n", err)
		os.Exit(sandboxHelperExitCode)
	}
}

func runLinuxSandboxHelper(specJSON string, args []string) error {
	if len(args) < 3 || args[1] != sandboxHelperArg {
		return fmt.Errorf("unexpected helper invocation")
	}
	name := args[2]
	targetArgs := args[3:]
	spec, err := parseLinuxSandboxSpec(specJSON)
	if err != nil {
		return err
	}
	env := cleanSandboxEnv(os.Environ())
	resolved, err := resolveSandboxTarget(name, env)
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	if err := applyLinuxSandbox(spec); err != nil {
		return err
	}
	execArgs := make([]string, 0, len(targetArgs)+1)
	execArgs = append(execArgs, name)
	execArgs = append(execArgs, targetArgs...)
	return syscall.Exec(resolved, execArgs, env)
}

func cleanSandboxEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, sandboxSpecEnv+"=") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func resolveSandboxTarget(name string, env []string) (string, error) {
	if name == "" || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("invalid executable name %q", name)
	}
	if strings.ContainsRune(name, '/') {
		return name, nil
	}
	pathEnv := ""
	for _, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			pathEnv = strings.TrimPrefix(entry, "PATH=")
			break
		}
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		return candidate, nil
	}
	return "", fmt.Errorf("executable %q not found in sandbox PATH", name)
}

func applyLinuxSandbox(spec linuxSandboxSpec) error {
	arch, err := linuxSandboxArch()
	if err != nil {
		return err
	}
	abi, err := landlockABI()
	if err != nil {
		return err
	}
	if abi < 4 {
		return fmt.Errorf("Landlock ABI %d is too old; ABI >= 4 is required for TCP network isolation", abi)
	}
	if err := setNoNewPrivs(); err != nil {
		return err
	}
	if err := restrictWithLandlock(spec, abi); err != nil {
		return err
	}
	return installSeccompFilter(arch)
}

func setNoNewPrivs() error {
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0)
	if errno != 0 {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", errno)
	}
	return nil
}

type landlockRulesetAttr struct {
	HandledAccessFS  uint64
	HandledAccessNet uint64
	Scoped           uint64
}

type landlockPathBeneathAttr struct {
	AllowedAccess uint64
	ParentFD      int32
	_             int32
}

type ruleKind int

const (
	ruleReadOnly ruleKind = iota
	ruleReadWrite
	ruleDevice
)

type ruleTarget struct {
	fd      int
	allowed uint64
	path    string
}

func restrictWithLandlock(spec linuxSandboxSpec, abi int) error {
	handledFS := landlockAccessFSExecute | landlockAccessFSWriteFile | landlockAccessFSReadFile |
		landlockAccessFSReadDir | landlockAccessFSRemoveDir | landlockAccessFSRemoveFile |
		landlockAccessFSMakeChar | landlockAccessFSMakeDir | landlockAccessFSMakeReg |
		landlockAccessFSMakeSock | landlockAccessFSMakeFifo | landlockAccessFSMakeBlock |
		landlockAccessFSMakeSym
	if abi >= 2 {
		handledFS |= landlockAccessFSRefer
	}
	if abi >= 3 {
		handledFS |= landlockAccessFSTruncate
	}
	if abi >= 5 {
		handledFS |= landlockAccessFSIoctlDev
	}
	handledNet := landlockAccessNetBindTCP | landlockAccessNetConnectTCP

	attr := landlockRulesetAttr{HandledAccessFS: handledFS, HandledAccessNet: handledNet}
	attrSize := uintptr(16)
	if abi >= 6 {
		attrSize = 24
	}
	fd, _, errno := syscall.Syscall(sysLandlockCreateRuleset, uintptr(unsafe.Pointer(&attr)), attrSize, 0)
	runtime.KeepAlive(&attr)
	if errno != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	rulesetFD := int(fd)
	defer syscall.Close(rulesetFD)

	var targets []ruleTarget
	seen := map[string]int{}
	addRule := func(path string, kind ruleKind, required bool) error {
		ruleFD, err := syscall.Open(path, oPathFlag|syscall.O_CLOEXEC, 0)
		if err != nil {
			if !required && (err == syscall.ENOENT || err == syscall.ENOTDIR) {
				return nil
			}
			return fmt.Errorf("linux sandbox: open %s: %w", path, err)
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(ruleFD, &st); err != nil {
			_ = syscall.Close(ruleFD)
			return fmt.Errorf("linux sandbox: fstat %s: %w", path, err)
		}
		var allowed uint64
		switch kind {
		case ruleReadWrite:
			if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
				allowed = handledFS &^ landlockAccessFSIoctlDev
			} else {
				allowed = landlockAccessFSReadFile | landlockAccessFSWriteFile | landlockAccessFSExecute
				if handledFS&landlockAccessFSTruncate != 0 {
					allowed |= landlockAccessFSTruncate
				}
				if handledFS&landlockAccessFSIoctlDev != 0 {
					allowed |= landlockAccessFSIoctlDev
				}
			}
		case ruleReadOnly:
			if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
				allowed = landlockAccessFSExecute | landlockAccessFSReadFile | landlockAccessFSReadDir
			} else {
				allowed = landlockAccessFSReadFile
			}
		case ruleDevice:
			allowed = landlockAccessFSReadFile | landlockAccessFSWriteFile
			if handledFS&landlockAccessFSTruncate != 0 {
				allowed |= landlockAccessFSTruncate
			}
			if handledFS&landlockAccessFSIoctlDev != 0 {
				allowed |= landlockAccessFSIoctlDev
			}
		}
		key := fmt.Sprintf("%d:%d", uint64(st.Dev), uint64(st.Ino))
		if idx, ok := seen[key]; ok {
			_ = syscall.Close(ruleFD)
			targets[idx].allowed |= allowed
			return nil
		}
		seen[key] = len(targets)
		targets = append(targets, ruleTarget{fd: ruleFD, allowed: allowed, path: path})
		return nil
	}

	for _, path := range spec.ReadWrite {
		if err := addRule(path, ruleReadWrite, true); err != nil {
			return err
		}
	}
	for _, path := range spec.ReadOnly {
		if err := addRule(path, ruleReadOnly, false); err != nil {
			return err
		}
	}
	for _, path := range spec.Devices {
		if err := addRule(path, ruleDevice, false); err != nil {
			return err
		}
	}
	defer func() {
		for _, t := range targets {
			_ = syscall.Close(t.fd)
		}
	}()
	for _, t := range targets {
		ruleAttr := landlockPathBeneathAttr{AllowedAccess: t.allowed, ParentFD: int32(t.fd)}
		_, _, errno := syscall.Syscall6(sysLandlockAddRule, uintptr(rulesetFD), landlockRulePathBeneath, uintptr(unsafe.Pointer(&ruleAttr)), 0, 0, 0)
		runtime.KeepAlive(&ruleAttr)
		if errno != 0 {
			return fmt.Errorf("linux sandbox: landlock_add_rule %s: %w", t.path, errno)
		}
	}
	_, _, errno = syscall.Syscall(sysLandlockRestrictSelf, uintptr(rulesetFD), 0, 0)
	if errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	return nil
}

func installSeccompFilter(arch seccompArch) error {
	filter, err := buildSeccompFilter(arch)
	if err != nil {
		return err
	}
	if len(filter) == 0 || len(filter) > 4096 {
		return fmt.Errorf("seccomp filter has invalid length %d", len(filter))
	}
	prog := sockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetSeccomp, seccompModeFilter, uintptr(unsafe.Pointer(&prog)), 0, 0, 0)
	runtime.KeepAlive(&prog)
	runtime.KeepAlive(filter)
	if errno != 0 {
		return fmt.Errorf("prctl(PR_SET_SECCOMP): %w", errno)
	}
	return nil
}
