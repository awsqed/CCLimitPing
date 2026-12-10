// Package cli wires up the limitping command-line interface.
package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wavever/CCLimitPing/internal/auth"
	"github.com/wavever/CCLimitPing/internal/config"
	"github.com/wavever/CCLimitPing/internal/provider"
	"github.com/wavever/CCLimitPing/internal/scheduler"
)

// Version is set at build time via -ldflags by the release pipeline. Leaving it
// empty everywhere else is deliberate: version() then derives the value from
// the module's own build info, so the tag is the single source of truth and
// there is no second copy to forget to bump. DevVersion marks a build that came
// from neither, which is any local `go build`.
var Version = ""

// DevVersion is reported for a build with no release identity. It is not a
// version number on purpose, so it can never compare as newer or older than a
// real release.
const DevVersion = "dev"

// version resolves the running binary's version for display: the release
// ldflag, else the module version recorded by `go install pkg@version`, else
// DevVersion tagged with the revision it was built from.
func version() string {
	if Version != "" {
		return strings.TrimPrefix(Version, "v")
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return DevVersion
	}
	if v := releaseVersion(bi.Main.Version); v != "" {
		return v
	}
	if rev := vcsRevision(bi); rev != "" {
		return DevVersion + "+" + rev
	}
	return DevVersion
}

// isReleaseVersion reports whether the binary knows which published release it
// is. A local build does not, so it must not be compared against the newest
// release — there is nothing meaningful to say about whether it is out of date.
func isReleaseVersion() bool { return releaseVersion(version()) != "" }

var releaseVersionRE = regexp.MustCompile(`^\d+(\.\d+)*$`)

// releaseVersion returns v without its leading "v" when it names a published
// release — bare numeric components and nothing else. A `go build` in a work
// tree reports a pseudo-version instead (0.9.1-0.20260909072312-7599547+dirty),
// which names no release, and neither does a pre-release or snapshot ldflag.
func releaseVersion(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if !releaseVersionRE.MatchString(v) {
		return ""
	}
	return v
}

// vcsRevision is the short commit a local build came from, plus a dirty marker
// when the work tree had uncommitted changes. Empty when Go recorded no VCS
// information (building outside a repository, or with -buildvcs=false).
func vcsRevision(bi *debug.BuildInfo) string {
	var rev string
	var dirty bool
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return ""
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if dirty {
		rev += "-dirty"
	}
	return rev
}

// BinaryAlias is the short name installed alongside the binary, so `lmp` is
// interchangeable with `limitping`. install.sh creates it as a symlink and
// `uninstall` removes it. It deliberately avoids the `lp*` namespace, which
// belongs to CUPS: `lp`, `lpq`, `lpr`, `lprm`, `lpstat` and friends ship on
// macOS and most Linux distributions, and installing into a directory that
// precedes /usr/bin on PATH would shadow the system printing commands.
const BinaryAlias = "lmp"

// invokedName is the name limitping was called as, so usage lines echo back the
// command the user actually typed. Only the alias is recognized: any other name
// (a renamed binary, the test runner) reads as limitping.
func invokedName() string {
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == BinaryAlias {
		return BinaryAlias
	}
	return "limitping"
}

// alternateName is the name limitping was not invoked as, advertised in the
// root help so both remain discoverable from either one.
func alternateName() string {
	if invokedName() == BinaryAlias {
		return "limitping"
	}
	return BinaryAlias
}

// Execute runs the root command.
func Execute() error {
	return newRootCmd().Execute()
}

func newRootCmd() *cobra.Command {
	text := localizedText()
	root := &cobra.Command{
		Use: invokedName(),
		// Purely informational — the root has no parent to resolve an alias
		// through. It makes `--help` render "Aliases: lmp, limitping" through
		// the same section that already advertises per-command aliases, so
		// whichever name you typed, the other one is discoverable.
		Aliases:       []string{alternateName()},
		Short:         text.rootShort,
		Long:          text.rootLong,
		SilenceUsage:  true,
		SilenceErrors: true,
		// Runs ahead of every subcommand; no subcommand defines its own
		// PersistentPreRun, which would shadow this one.
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			if !skipsUpdateNotice(cmd) {
				updateNotice(cmd.Context(), cmd.OutOrStdout(), text, os.Stdin)
			}
		},
	}
	if text.usageTemplate != "" {
		root.SetUsageTemplate(text.usageTemplate)
	}
	root.AddCommand(newStatusCmd(), newPingCmd(), newWatchCmd(), newScheduleCmd(), newContinueCmd(), newRedeemCmd(), newBackgroundCmd(), newConfigCmd(), newHooksCmd(), newHookCmd(), newUpgradeCmd(), newUninstallCmd(), newVersionCmd())
	localizeCompletionCommand(root, text)
	root.SetHelpCommand(newHelpCommand(text))
	localizeHelpFlags(root, text)
	localizeInvocations(root)
	return root
}

// localizeInvocations rewrites the `limitping <command>` examples in the help
// text to whichever name the binary was invoked as, so they stay copy-pasteable
// under the alias. Only invocations are touched: a bare "limitping" is the
// product name ("limitping watches usage in the background") and stays put.
// A no-op unless the alias was used.
func localizeInvocations(root *cobra.Command) {
	name := invokedName()
	if name == "limitping" {
		return
	}
	// Execute() attaches the help command; do it now so `limitping help` in the
	// usage footer counts as an invocation. Idempotent, and Execute repeats it.
	root.InitDefaultHelpCmd()
	pattern := invocationPattern(root)
	rewrite := func(s string) string {
		if s == "" {
			return s
		}
		return pattern.ReplaceAllString(s, name+" $1")
	}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		cmd.Short = rewrite(cmd.Short)
		cmd.Long = rewrite(cmd.Long)
		cmd.Example = rewrite(cmd.Example)
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)

	// The usage footer ("Type limitping help [command] ...") lives in the
	// template, which children inherit from the root.
	if tmpl := rewrite(root.UsageTemplate()); tmpl != root.UsageTemplate() {
		root.SetUsageTemplate(tmpl)
	}
}

// invocationPattern matches "limitping " followed by a real command name or
// alias from the tree (at a word boundary, so the prose "limitping watches" is
// left alone), plus the flag forms.
func invocationPattern(root *cobra.Command) *regexp.Regexp {
	seen := map[string]bool{}
	tokens := []string{`--?\w[\w-]*`} // --help, -h
	var collect func(*cobra.Command)
	collect = func(cmd *cobra.Command) {
		for _, child := range cmd.Commands() {
			for _, token := range append([]string{child.Name()}, child.Aliases...) {
				if !seen[token] {
					seen[token] = true
					tokens = append(tokens, regexp.QuoteMeta(token))
				}
			}
			collect(child)
		}
	}
	collect(root)
	return regexp.MustCompile(`\blimitping ((?:` + strings.Join(tokens, "|") + `)\b)`)
}

func newHelpCommand(text cliText) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "help [command]",
		Short: text.helpCommandShort,
		Long:  text.helpCommandLong,
		Run: func(cmd *cobra.Command, args []string) {
			target, _, err := cmd.Root().Find(args)
			if target == nil || err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s %#q\n", text.helpUnknownTopic, args)
				_ = cmd.Root().Usage()
				return
			}
			target.InitDefaultHelpFlag()
			localizeHelpFlag(target, text)
			_ = target.Help()
		},
	}
	cmd.InitDefaultHelpFlag()
	localizeHelpFlag(cmd, text)
	return cmd
}

func localizeHelpFlags(cmd *cobra.Command, text cliText) {
	cmd.InitDefaultHelpFlag()
	localizeHelpFlag(cmd, text)
	for _, child := range cmd.Commands() {
		localizeHelpFlags(child, text)
	}
}

func localizeHelpFlag(cmd *cobra.Command, text cliText) {
	if flag := cmd.Flags().Lookup("help"); flag != nil {
		flag.Usage = text.helpFlag
	}
}

func localizeCompletionCommand(root *cobra.Command, text cliText) {
	root.InitDefaultCompletionCmd()
	cmd := findChildCommand(root, "completion")
	if cmd == nil {
		return
	}
	cmd.Short = text.completionShort
	cmd.Long = text.completionLong

	for _, child := range cmd.Commands() {
		child.Short = fmt.Sprintf(text.completionShellShort, child.Name())
		child.Long = fmt.Sprintf(text.completionShellLong, child.Name())
		if flag := child.Flags().Lookup("no-descriptions"); flag != nil {
			flag.Usage = text.completionNoDescFlag
		}
	}
}

func findChildCommand(parent *cobra.Command, name string) *cobra.Command {
	for _, child := range parent.Commands() {
		if child.Name() == name {
			return child
		}
	}
	return nil
}

func newVersionCmd() *cobra.Command {
	text := localizedText()
	return &cobra.Command{
		Use:     "version",
		Aliases: []string{"v", "ver"},
		Short:   text.versionShort,
		Args:    cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "limitping %s\n", version())

			// An upgrade is driven by the binary being replaced, so a version
			// that predates the alias installs a binary whose --help advertises
			// `lmp` without ever creating one — and the user has no way to know
			// a second `upgrade` would fix it. Every released `upgrade` ends by
			// running `<new binary> version`, which makes this the one place a
			// new build gets to act on its own behalf after an old one upgraded
			// it. Cheap (a readlink), idempotent, and bound by the same
			// ownership rules as install.sh. It reports on stderr so `version`
			// stdout stays exactly one parseable line.
			if exe, err := currentExecutable(); err == nil {
				ensureAlias(exe, cmd.ErrOrStderr())
			}
		},
	}
}

// providerKinds is the stable order of provider kinds in selections.
var providerKinds = []string{"claude", "codex", "opencode-go"}

// buildProvider constructs the provider instance for a resolved account.
func buildProvider(a config.Account) provider.Provider {
	switch a.Key.Kind {
	case "claude":
		return provider.NewClaude(a)
	case "codex":
		return provider.NewCodex(a)
	default:
		return provider.NewOpenCodeGo(a)
	}
}

// selectAccounts resolves a selector to accounts in config order.
//
// An empty selector or "all" means every enabled account, restricted to
// allowedKinds when given. A bare kind means every configured account of that
// kind, disabled ones included; a full kind:name means exactly that account.
// No selector is case-folded and no comma list is accepted.
func selectAccounts(cfg config.Config, selector string, allowedKinds ...string) ([]config.Account, error) {
	accounts, err := cfg.Accounts()
	if err != nil {
		return nil, err
	}
	allowed := func(kind string) bool {
		return len(allowedKinds) == 0 || slices.Contains(allowedKinds, kind)
	}
	wantKinds := func() string {
		if len(allowedKinds) == 0 {
			return "claude, codex, opencode-go, or all"
		}
		return strings.Join(allowedKinds, ", ") + ", or all"
	}

	if selector == "" || selector == "all" {
		var out []config.Account
		for _, a := range accounts {
			if a.Enabled && allowed(a.Key.Kind) {
				out = append(out, a)
			}
		}
		if len(out) == 0 {
			if len(allowedKinds) > 0 {
				return nil, fmt.Errorf("no enabled accounts support %s", strings.Join(allowedKinds, " or "))
			}
			return nil, fmt.Errorf("no providers enabled in config")
		}
		return rejectExplicitOpenCode(out)
	}

	if !strings.Contains(selector, ":") {
		if !slices.Contains(providerKinds, selector) {
			return nil, fmt.Errorf("unknown provider %q (want %s)", selector, wantKinds())
		}
		if !allowed(selector) {
			return nil, fmt.Errorf("unsupported provider %q (want %s)", selector, wantKinds())
		}
		var out []config.Account
		for _, a := range accounts {
			if a.Key.Kind == selector {
				out = append(out, a)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("no %s accounts configured", selector)
		}
		return rejectExplicitOpenCode(out)
	}

	key, err := config.ParseAccountKey(selector)
	if err != nil {
		return nil, fmt.Errorf("malformed account %q (want kind:name)", selector)
	}
	if !slices.Contains(providerKinds, key.Kind) {
		return nil, fmt.Errorf("unknown provider %q (want %s)", key.Kind, wantKinds())
	}
	if !allowed(key.Kind) {
		return nil, fmt.Errorf("unsupported provider %q (want %s)", key.Kind, wantKinds())
	}
	for _, a := range accounts {
		if a.Key == key {
			return rejectExplicitOpenCode([]config.Account{a})
		}
	}
	return nil, fmt.Errorf("unknown account %q", key.String())
}

// rejectExplicitOpenCode keeps the unimplemented explicit-directory route from
// reaching a spawn or scheduler goroutine. The provider performs the same
// check as a second line of defense.
func rejectExplicitOpenCode(accounts []config.Account) ([]config.Account, error) {
	for _, a := range accounts {
		if a.Key.Kind == "opencode-go" && !a.DefaultStore {
			return nil, fmt.Errorf("%s: explicit OpenCode Go credential directories are disabled until CLI login isolation is verified", a.Key)
		}
	}
	return accounts, nil
}

// selectProviders resolves a selector to provider instances.
func selectProviders(cfg config.Config, selector string) ([]provider.Provider, error) {
	accounts, err := selectAccounts(cfg, selector)
	if err != nil {
		return nil, err
	}
	ps := make([]provider.Provider, 0, len(accounts))
	for _, a := range accounts {
		ps = append(ps, buildProvider(a))
	}
	return ps, nil
}

// makeTarget pairs a provider with the scheduling options from its account.
func makeTarget(p provider.Provider) (scheduler.Target, error) {
	a := p.Account()
	pc := a.ProviderConfig
	var anchor time.Time
	if pc.AlignStart != "" {
		t, err := time.Parse(time.RFC3339, pc.AlignStart)
		if err != nil {
			return scheduler.Target{}, fmt.Errorf("%s align_start: %w", a.Key, err)
		}
		anchor = t
	}
	return scheduler.Target{Provider: p, AlignStart: anchor, ActiveHours: pc.ActiveHours, AutoRedeem: pc.AutoRedeem}, nil
}

// selectTargets resolves a selector to scheduler targets.
func selectTargets(cfg config.Config, selector string) ([]scheduler.Target, error) {
	accounts, err := selectAccounts(cfg, selector)
	if err != nil {
		return nil, err
	}
	targets := make([]scheduler.Target, 0, len(accounts))
	for _, a := range accounts {
		t, err := makeTarget(buildProvider(a))
		if err != nil {
			return nil, err
		}
		targets = append(targets, t)
	}
	return targets, nil
}

// providerFlagName is the flag that selects accounts on commands that also keep
// a positional selector.
const providerFlagName = "provider"

// selectorFrom resolves a command's selector from its --provider flag or its
// one optional positional argument. Using both is an error, as is an explicitly
// empty flag value; no value at all means "all".
func selectorFrom(cmd *cobra.Command, args []string) (string, error) {
	if cmd.Flags().Changed(providerFlagName) {
		v, _ := cmd.Flags().GetString(providerFlagName)
		if v == "" {
			return "", fmt.Errorf("--%s requires a value", providerFlagName)
		}
		if len(args) > 0 {
			return "", fmt.Errorf("--%s cannot be combined with a positional selector", providerFlagName)
		}
		return v, nil
	}
	if len(args) > 0 {
		return args[0], nil
	}
	return "all", nil
}

func claudeLocation(a config.Account) auth.ClaudeLocation {
	return auth.ClaudeLocation{Dir: a.CredentialDir, DefaultStore: a.DefaultStore}
}

// accountEnv returns a fresh child environment routed to one account.
func accountEnv(base []string, a config.Account) []string {
	switch a.Key.Kind {
	case "claude":
		return auth.ClaudeEnv(base, claudeLocation(a))
	case "codex":
		return auth.CodexEnv(base, a.CredentialDir)
	}
	return append([]string(nil), base...)
}
