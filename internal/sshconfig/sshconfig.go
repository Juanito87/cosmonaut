// Package sshconfig manages the local SSH configuration for codespace
// connections. It writes per-codespace config files into
// ~/.ssh/cosmonaut/ and ensures the main ~/.ssh/config includes them.
package sshconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/linuskendall/cosmonaut/internal/fileutil"
)

const (
	SSHIncludeLine  = "Include ~/.ssh/cosmonaut/*.conf"
	coderConfigFile = "coder.conf"
)

// HostStarScopedLine is the form a bare `Host *` is rewritten to when the
// user accepts the scoping fix. The negation patterns prevent the
// catch-all block from contributing IdentityFile / IdentityAgent / etc.
// to codespace hosts (gh emits both `cs-*` and `cs.*` aliases).
const HostStarScopedLine = "Host * !cs-* !cs.*"

// MainConfigBackupSuffix is appended to the main ssh config path for the
// one-shot backup written before ScopeHostStarBlocks first modifies it.
const MainConfigBackupSuffix = ".cosmonaut.bak"

var hostAliasRe = regexp.MustCompile(`(?m)^\s*Host\s+([^\s]+)\s*$`)

// hostStarLineRe matches lines that are exactly `Host *` (case-insensitive,
// any leading whitespace, any trailing whitespace). More complex patterns
// like `Host *.example.com`, `Host * server1`, or `Host * !already` are
// deliberately not matched — those are too risky to rewrite blindly.
var hostStarLineRe = regexp.MustCompile(`(?im)^([ \t]*)Host[ \t]+\*[ \t]*$`)

// ParsePrimaryHostAlias extracts the first concrete Host entry from SSH config text.
func ParsePrimaryHostAlias(sshConfig string) (string, error) {
	matches := hostAliasRe.FindAllStringSubmatch(sshConfig, -1)
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		alias := match[1]
		if isConcreteHostAlias(alias) {
			return alias, nil
		}
	}
	return "", fmt.Errorf("could not find a concrete Host entry in SSH config output")
}

// EnsureIncludeLine ensures the SSH include line is at the top of the config.
// It removes any existing copy and prepends it.
func EnsureIncludeLine(configText string) string {
	var lines []string
	for _, line := range strings.Split(configText, "\n") {
		if strings.TrimSpace(line) != SSHIncludeLine {
			lines = append(lines, line)
		}
	}
	body := strings.TrimRight(strings.Join(lines, "\n"), "\n")
	if body != "" {
		return SSHIncludeLine + "\n" + body + "\n"
	}
	return SSHIncludeLine + "\n"
}

// SSHPaths holds the resolved SSH directory paths.
type SSHPaths struct {
	MainConfigPath string
	IncludeDir     string
}

// ResolvePaths returns the SSH paths for the current platform.
func ResolvePaths() SSHPaths {
	home, _ := os.UserHomeDir()
	sshDir := filepath.Join(home, ".ssh")
	return SSHPaths{
		MainConfigPath: filepath.Join(sshDir, "config"),
		IncludeDir:     filepath.Join(sshDir, "cosmonaut"),
	}
}

// CodespaceConfigPath returns the path for a codespace-specific SSH config.
func (p SSHPaths) CodespaceConfigPath(codespaceName string) string {
	return filepath.Join(p.IncludeDir, codespaceName+".conf")
}

func (p SSHPaths) WorkspaceConfigPath(provider, workspaceName string) string {
	// NOTE: cannot import provider package due to import cycle
	// (provider imports sshconfig). Keep these literals in sync with
	// provider.NameCoder / provider.NameGitHub.
	if provider == "coder" {
		return filepath.Join(p.IncludeDir, coderConfigFile)
	}
	if provider == "github" || provider == "" {
		return filepath.Join(p.IncludeDir, workspaceName+".conf")
	}
	return filepath.Join(p.IncludeDir, provider+"-"+workspaceName+".conf")
}

// ProviderAndNameFromFilename reverses WorkspaceConfigPath's naming so a
// caller walking IncludeDir can map a *.conf back to the (provider, name)
// pair that produced it. The mapping mirrors WorkspaceConfigPath:
//
//   - "coder.conf"  -> ("coder", "")        // shared Coder file
//   - "<name>.conf" -> ("github", "<name>") // GitHub codespace
//
// Today GitHub is the only provider that writes per-workspace files
// (Coder shares coder.conf), so every non-"coder.conf" filename maps to
// a GitHub workspace whose name may itself contain "-" (e.g.
// "cs-abc-123"). If a future provider adds "<provider>-<name>.conf"
// filenames, extend this function to recognize the prefix.
func ProviderAndNameFromFilename(filename string) (provider, name string) {
	base := strings.TrimSuffix(filepath.Base(filename), ".conf")
	if base == "" {
		return "github", ""
	}
	if base == "coder" {
		return "coder", ""
	}
	return "github", base
}

// includeLineRe matches an actual, uncommented include line. A raw
// substring check was used before, which a commented-out
// `# Include ~/.ssh/cosmonaut/*.conf` satisfied — permanently disabling
// setup with no diagnostic once a user commented the line to debug.
var includeLineRe = regexp.MustCompile(`(?m)^[ \t]*[Ii]nclude[ \t]+~/\.ssh/cosmonaut/\*\.conf[ \t]*$`)

// topLevelStanzaRe finds the first Host/Match directive; an include that
// appears after it is scoped to that block by OpenSSH and does not apply
// globally.
var topLevelStanzaRe = regexp.MustCompile(`(?mi)^[ \t]*(Host|Match)[ \t]`)

// hasGlobalIncludeLine reports whether config contains our include line
// in the global section (before any Host/Match stanza).
func hasGlobalIncludeLine(config string) bool {
	loc := includeLineRe.FindStringIndex(config)
	if loc == nil {
		return false
	}
	if stanza := topLevelStanzaRe.FindStringIndex(config); stanza != nil && stanza[0] < loc[0] {
		return false
	}
	return true
}

// EnsureConfigIncludesGenerated ensures the main SSH config includes the generated configs.
func EnsureConfigIncludesGenerated(mainConfigPath string) error {
	current, err := os.ReadFile(mainConfigPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	currentStr := string(current)
	if hasGlobalIncludeLine(currentStr) {
		return nil
	}

	updated := EnsureIncludeLine(currentStr)
	dir := filepath.Dir(mainConfigPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Atomic write: a crash mid-write of ~/.ssh/config would otherwise
	// lock the user out of every SSH host they use.
	return fileutil.WriteFileAtomic(mainConfigPath, []byte(updated), 0o600)
}

func EnsureMainConfigIncludesGenerated(mainConfigPath string) error {
	return EnsureConfigIncludesGenerated(mainConfigPath)
}

// NeedsHostStarScoping reports whether mainConfigPath contains any bare
// `Host *` lines that should be narrowed so the catch-all block doesn't
// apply to codespace hosts. Returns false on read errors or missing file
// (the GUI banner shouldn't pester users without an actionable fix).
func NeedsHostStarScoping(mainConfigPath string) bool {
	data, err := os.ReadFile(mainConfigPath)
	if err != nil {
		return false
	}
	return hostStarLineRe.Match(data)
}

// ScopeHostStarBlocks rewrites bare `Host *` lines in mainConfigPath to
// `Host * !cs-* !cs.*` so codespace hosts skip catch-all auth rules
// (e.g. an IdentityFile pointing at a YubiKey-resident SK key that
// blocks ssh when the device isn't plugged in). Idempotent.
//
// Writes a one-shot backup to mainConfigPath+MainConfigBackupSuffix
// before the first modification, so the user can recover the original
// if the rewrite breaks something else for them. Subsequent runs leave
// the existing backup untouched.
func ScopeHostStarBlocks(mainConfigPath string) (bool, error) {
	data, err := os.ReadFile(mainConfigPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	updated := hostStarLineRe.ReplaceAllString(string(data), "${1}"+HostStarScopedLine)
	if updated == string(data) {
		return false, nil
	}
	backup := mainConfigPath + MainConfigBackupSuffix
	if _, err := os.Stat(backup); os.IsNotExist(err) {
		// Match the original file's mode: ~/.ssh/config is commonly 0600
		// and the backup holds the same content, so a 0644 copy would
		// quietly loosen its permissions.
		mode := os.FileMode(0o600)
		if st, err := os.Stat(mainConfigPath); err == nil {
			mode = st.Mode().Perm()
		}
		if err := os.WriteFile(backup, data, mode); err != nil {
			return false, fmt.Errorf("backup %s: %w", backup, err)
		}
	}
	return true, fileutil.WriteFileAtomic(mainConfigPath, []byte(updated), 0o600)
}

// ReadExistingAlias reads the SSH alias from an existing codespace config file.
// Returns the alias and true if the file exists and contains a valid Host entry,
// or empty string and false otherwise.
func ReadExistingAlias(includeDir, codespaceName string) (string, bool) {
	path := filepath.Join(includeDir, codespaceName+".conf")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	alias, err := ParsePrimaryHostAlias(string(data))
	if err != nil {
		return "", false
	}
	return alias, true
}

func ReadExistingWorkspaceAlias(paths SSHPaths, provider, workspaceName string) (string, bool) {
	path := paths.WorkspaceConfigPath(provider, workspaceName)
	// NOTE: cannot import provider package due to import cycle
	// (provider imports sshconfig). Keep this literal in sync with
	// provider.NameCoder.
	if provider == "coder" {
		if _, err := os.Stat(path); err != nil {
			return "", false
		}
		return workspaceName + ".coder", true
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	alias, err := ParsePrimaryHostAlias(string(data))
	if err != nil {
		return "", false
	}
	return alias, true
}

func isConcreteHostAlias(alias string) bool {
	return alias != "" && !strings.ContainsAny(alias, "*!?")
}

// managedExtrasVersion is bumped whenever the managed extras body shape
// changes, so existing on-disk confs get rewritten by
// RefreshAllManagedExtras on the next applet start.
//
//	v1 -> v2: added IdentityAgent / PKCS11Provider none
//	v2 -> v3: added optional ControlMaster + ControlPath + ControlPersist
const managedExtrasVersion = 3

// keepaliveExtras is the always-on portion of the managed block.
// Indented two spaces so it sits inside the surrounding `Host` block.
//
// Keepalive: ServerAliveInterval pings every 15s, ServerAliveCountMax
// drops after 3 missed pongs (45s), ConnectionAttempts retries the
// initial connection 3x.
//
// IdentityAgent/PKCS11Provider none isolate codespace auth from the
// user's main SSH agent and PKCS#11 provider, so connections don't fail
// when a smartcard/YubiKey configured in ~/.ssh/config isn't plugged in.
// gh emits explicit IdentityFile + IdentitiesOnly yes for codespaces, so
// no agent is needed here.
const keepaliveExtras = `  ServerAliveInterval 15
  ServerAliveCountMax 3
  ConnectionAttempts 3
  IdentityAgent none
  PKCS11Provider none
`

// controlMasterExtras multiplexes additional SSH sessions over a single
// TCP connection so reconnects feel instant. ControlPath uses %C (a
// hash of host/port/user) under ~/.ssh/cosmonaut/ so masters land in
// the cosmonaut-owned dir and stay tidy. ControlPersist 10m keeps the
// master alive briefly after the last child exits.
const controlMasterExtras = `  ControlMaster auto
  ControlPath ~/.ssh/cosmonaut/cm-%C
  ControlPersist 10m
`

// ManagedExtrasOptions toggles optional pieces of the managed block.
// Defaults (zero value) keep only the keepalive/identity lines.
type ManagedExtrasOptions struct {
	// ControlMaster enables ControlMaster auto + ControlPersist 10m so
	// subsequent sessions reuse one TCP connection.
	ControlMaster bool
}

const (
	managedBeginPrefix = "  # BEGIN cosmonaut managed extras"
	managedEndPrefix   = "  # END cosmonaut managed extras"
)

// BuildManagedExtras returns the sentinel-bracketed managed block for the
// given options. Exposed so callers can preview what will be written.
func BuildManagedExtras(opts ManagedExtrasOptions) string {
	body := keepaliveExtras
	if opts.ControlMaster {
		body += controlMasterExtras
	}
	return fmt.Sprintf("%s v%d\n%s%s v%d\n",
		managedBeginPrefix, managedExtrasVersion,
		body,
		managedEndPrefix, managedExtrasVersion)
}

// hostStanzaStartRe matches a `Host ` directive at the start of a line.
// Case-sensitive (OpenSSH treats `Host`/`host`/`HOST` interchangeably, but
// the cosmonaut-managed confs we own always emit `Host` with a capital H,
// and the safety check exists specifically to refuse mis-attaching to
// non-Host trailing content so a stricter match is the right call).
var hostStanzaStartRe = regexp.MustCompile(`(?m)^Host[ \t]`)

// matchStanzaStartRe matches a `Match ` directive at the start of a line.
var matchStanzaStartRe = regexp.MustCompile(`(?m)^Match[ \t]`)

// applyManagedExtras returns content with any prior managed block (or
// legacy unmarked extras from cosmonaut < v0.8.x) replaced by the
// current managed block. Idempotent: applying twice yields the same
// output as applying once.
//
// Returns an error if the trimmed content does not end inside a `Host`
// stanza — i.e. the most recent top-level `Host ` line is not later in
// the file than any `Match ` line. An empty (or whitespace-only) file is
// allowed and yields just the managed block. This guards against
// silently mis-attaching the indented directives to a trailing comment,
// `Match` block, or other non-Host content.
func applyManagedExtras(content string, opts ManagedExtrasOptions) (string, error) {
	content = stripManagedBlock(content)
	body := strings.TrimRight(content, "\n")
	extras := BuildManagedExtras(opts)
	if strings.TrimSpace(body) == "" {
		return extras, nil
	}
	if !endsInHostStanza(body) {
		return "", fmt.Errorf("applyManagedExtras: file does not end with a Host stanza; refusing to mis-attach managed block")
	}
	return body + "\n" + extras, nil
}

// endsInHostStanza reports whether body's trailing stanza is a `Host`
// block — i.e. the offset of the last `Host ` line at column 0 is
// greater than the offset of the last `Match ` line at column 0. A body
// with no top-level `Host` line is never inside a Host stanza.
func endsInHostStanza(body string) bool {
	hostIdxs := hostStanzaStartRe.FindAllStringIndex(body, -1)
	if len(hostIdxs) == 0 {
		return false
	}
	lastHost := hostIdxs[len(hostIdxs)-1][0]
	matchIdxs := matchStanzaStartRe.FindAllStringIndex(body, -1)
	if len(matchIdxs) == 0 {
		return true
	}
	lastMatch := matchIdxs[len(matchIdxs)-1][0]
	return lastHost > lastMatch
}

// stripManagedBlock removes the cosmonaut-managed tail from content.
// It handles both sentinel-bracketed blocks (current) and legacy bare
// extras starting with `  ServerAliveInterval 15` at column 0 of a
// line (pre-sentinel cosmonaut versions).
func stripManagedBlock(content string) string {
	if i := indexAtLineStart(content, managedBeginPrefix); i >= 0 {
		after := content[i:]
		if j := strings.Index(after, managedEndPrefix); j >= 0 {
			tail := after[j:]
			if eol := strings.IndexByte(tail, '\n'); eol >= 0 {
				return content[:i] + tail[eol+1:]
			}
			return content[:i]
		}
	}
	if i := indexAtLineStart(content, "  ServerAliveInterval 15"); i >= 0 && isLegacyExtrasTail(content[i:]) {
		return content[:i]
	}
	return content
}

// isLegacyExtrasTail reports whether tail consists solely of the lines a
// pre-sentinel cosmonaut wrote. The legacy strip may only fire when
// everything from the match to EOF is ours: a coder-config-ssh-generated
// or hand-edited conf that happens to contain `  ServerAliveInterval 15`
// mid-file used to lose every later Host stanza on each applet start.
func isLegacyExtrasTail(tail string) bool {
	allowed := map[string]bool{
		"ServerAliveInterval 15": true,
		"ServerAliveCountMax 3":  true,
		"ConnectionAttempts 3":   true,
		"IdentityAgent none":     true,
		"PKCS11Provider none":    true,
	}
	for _, line := range strings.Split(tail, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !allowed[line] {
			return false
		}
	}
	return true
}

// indexAtLineStart finds substr in content, but only at the start of a
// line (offset 0 or right after \n). Returns -1 if not found.
func indexAtLineStart(content, substr string) int {
	from := 0
	for {
		i := strings.Index(content[from:], substr)
		if i < 0 {
			return -1
		}
		abs := from + i
		if abs == 0 || content[abs-1] == '\n' {
			return abs
		}
		from = abs + 1
	}
}

// WriteCodespaceConfig writes the SSH config for a codespace, replacing
// any prior cosmonaut-managed tail with one built from opts.
func WriteCodespaceConfig(includeDir, codespaceName, content string, opts ManagedExtrasOptions) error {
	if err := os.MkdirAll(includeDir, 0o700); err != nil {
		return err
	}
	content, err := applyManagedExtras(content, opts)
	if err != nil {
		return err
	}
	path := filepath.Join(includeDir, codespaceName+".conf")
	return fileutil.WriteFileAtomic(path, []byte(content), 0o644)
}

func WriteWorkspaceConfig(includeDir, provider, workspaceName, content string, opts ManagedExtrasOptions) error {
	if err := os.MkdirAll(includeDir, 0o700); err != nil {
		return err
	}
	content, err := applyManagedExtras(content, opts)
	if err != nil {
		return err
	}
	path := SSHPaths{IncludeDir: includeDir}.WorkspaceConfigPath(provider, workspaceName)
	return fileutil.WriteFileAtomic(path, []byte(content), 0o644)
}

func EnsureWorkspaceConfig(paths SSHPaths, provider, workspaceName, content string, opts ManagedExtrasOptions) error {
	if err := os.MkdirAll(paths.IncludeDir, 0o700); err != nil {
		return err
	}
	if err := EnsureConfigIncludesGenerated(paths.MainConfigPath); err != nil {
		return err
	}
	return WriteWorkspaceConfig(paths.IncludeDir, provider, workspaceName, content, opts)
}

// RefreshManagedExtras rewrites the managed block in path so it matches the
// current version and the given opts. Returns true if the file was changed.
// No-op if already current or if the file doesn't exist.
func RefreshManagedExtras(path string, opts ManagedExtrasOptions) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	updated, err := applyManagedExtras(string(data), opts)
	if err != nil {
		return false, err
	}
	if updated == string(data) {
		return false, nil
	}
	return true, fileutil.WriteFileAtomic(path, []byte(updated), 0o644)
}

// RefreshAllManagedExtras walks includeDir and refreshes the managed block
// in every *.conf file. optsFor maps a conf filename (e.g. "cs-abc.conf") to
// the options for that file; if nil, every file gets the zero options (no
// ControlMaster). Returns the number of files updated. Safe to call on
// every applet startup: idempotent and cheap.
func RefreshAllManagedExtras(includeDir string, optsFor func(filename string) ManagedExtrasOptions) (int, error) {
	entries, err := os.ReadDir(includeDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	n := 0
	var errs []error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
			continue
		}
		if e.Name() == coderConfigFile {
			continue
		}
		full := filepath.Join(includeDir, e.Name())
		var opts ManagedExtrasOptions
		if optsFor != nil {
			opts = optsFor(e.Name())
		}
		changed, err := RefreshManagedExtras(full, opts)
		if err != nil {
			// Keep sweeping: one stray hand-made .conf must not block the
			// refresh of every file after it on each applet start.
			errs = append(errs, fmt.Errorf("%s: %w", full, err))
			continue
		}
		if changed {
			n++
		}
	}
	return n, errors.Join(errs...)
}
