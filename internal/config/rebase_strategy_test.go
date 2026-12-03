package config

import (
	"strings"
	"testing"
)

// resolveRebaseStrategy runs one global YAML document and one repository pair
// (trusted default-branch copy + pushed-branch copy) through the same path the
// daemon uses, and returns the strategy the rebase step would see.
func resolveRebaseStrategy(t *testing.T, globalYAML, trustedRepoYAML, pushedRepoYAML string) string {
	t.Helper()
	global, err := LoadGlobalFromBytes([]byte(globalYAML))
	if err != nil {
		t.Fatalf("load global config: %v", err)
	}
	trusted, err := LoadRepoFromBytes([]byte(trustedRepoYAML))
	if err != nil {
		t.Fatalf("load trusted repo config: %v", err)
	}
	pushed, err := LoadRepoFromBytes([]byte(pushedRepoYAML))
	if err != nil {
		t.Fatalf("load pushed repo config: %v", err)
	}
	return Merge(global, EffectiveRepoConfig(pushed, trusted, false)).Rebase.Strategy
}

// unset is an empty YAML document: the loaders reject a zero-byte one.
const unsetRebaseYAML = "{}\n"

func TestRebaseStrategy_DefaultsToRebase(t *testing.T) {
	t.Parallel()
	const unset = unsetRebaseYAML
	if got := resolveRebaseStrategy(t, unset, unset, unset); got != RebaseStrategyRebase {
		t.Fatalf("Rebase.Strategy = %q, want %q for an unset config", got, RebaseStrategyRebase)
	}
}

func TestRebaseStrategy_GlobalAndProjectPrecedence(t *testing.T) {
	t.Parallel()
	const unset = unsetRebaseYAML
	const merge = "rebase:\n  strategy: merge\n"
	const rebase = "rebase:\n  strategy: rebase\n"

	for _, tc := range []struct {
		name            string
		global, trusted string
		want            string
		why             string
	}{
		{"global only", merge, unset, RebaseStrategyMerge, "the operator's machine-wide default applies"},
		{"repo only", unset, merge, RebaseStrategyMerge, "a repository can select the merge shape on its own"},
		{"repo overrides global", merge, rebase, RebaseStrategyRebase, "the maintainer of the repository has the last word"},
		{"repo opts in over global rebase", rebase, merge, RebaseStrategyMerge, "an explicit repo value wins in both directions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveRebaseStrategy(t, tc.global, tc.trusted, unset); got != tc.want {
				t.Fatalf("Rebase.Strategy = %q, want %q: %s", got, tc.want, tc.why)
			}
		})
	}
}

// rebase.strategy decides whether integrating a moved base leaves an auditable
// merge commit behind, so a pushed branch must not be able to change it in
// either direction.
func TestRebaseStrategy_TrustedOnly(t *testing.T) {
	t.Parallel()
	const unset = unsetRebaseYAML
	const merge = "rebase:\n  strategy: merge\n"
	const rebase = "rebase:\n  strategy: rebase\n"

	if got := resolveRebaseStrategy(t, unset, merge, rebase); got != RebaseStrategyMerge {
		t.Fatalf("Rebase.Strategy = %q, want %q: a pushed branch must not opt out of the trusted merge shape", got, RebaseStrategyMerge)
	}
	if got := resolveRebaseStrategy(t, unset, unset, merge); got != RebaseStrategyRebase {
		t.Fatalf("Rebase.Strategy = %q, want %q: a pushed branch must not select the shape on its own", got, RebaseStrategyRebase)
	}
}

func TestRebaseStrategy_TrustedOnlyEvenWithRepoCommandsOptIn(t *testing.T) {
	t.Parallel()
	global, err := LoadGlobalFromBytes([]byte("{}\n"))
	if err != nil {
		t.Fatal(err)
	}
	trusted, err := LoadRepoFromBytes([]byte("allow_repo_commands: true\nrebase:\n  strategy: merge\n"))
	if err != nil {
		t.Fatal(err)
	}
	pushed, err := LoadRepoFromBytes([]byte("rebase:\n  strategy: rebase\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := Merge(global, EffectiveRepoConfig(pushed, trusted, true)).Rebase.Strategy; got != RebaseStrategyMerge {
		t.Fatalf("Rebase.Strategy = %q, want %q: the commands opt-in covers what a branch runs, not the shape of its integration", got, RebaseStrategyMerge)
	}
}

func TestRebaseStrategy_RejectsUnknownValue(t *testing.T) {
	t.Parallel()
	if _, err := LoadRepoFromBytes([]byte("rebase:\n  strategy: merges\n")); err == nil {
		t.Fatal("expected an unknown repo rebase.strategy to fail the config closed")
	} else if !strings.Contains(err.Error(), "rebase.strategy") {
		t.Fatalf("error does not name the setting: %v", err)
	}
	if _, err := LoadGlobalFromBytes([]byte("rebase:\n  strategy: squash\n")); err == nil {
		t.Fatal("expected an unknown global rebase.strategy to fail the config closed")
	}
}

// An empty value means "not set" rather than a third strategy, so commenting
// the value out cannot silently invent behavior.
func TestRebaseStrategy_EmptyValueKeepsTheDefault(t *testing.T) {
	t.Parallel()
	if got := resolveRebaseStrategy(t, "rebase:\n  strategy: \"\"\n", unsetRebaseYAML, unsetRebaseYAML); got != RebaseStrategyRebase {
		t.Fatalf("Rebase.Strategy = %q, want %q for an empty value", got, RebaseStrategyRebase)
	}
}

// resolveRebaseStrategyForRemote is resolveRebaseStrategy through the
// remote-aware merge the daemon actually calls, so a matching
// repository_overrides entry takes part.
func resolveRebaseStrategyForRemote(t *testing.T, globalYAML, trustedRepoYAML, pushedRepoYAML, remote string) string {
	t.Helper()
	global, err := LoadGlobalFromBytes([]byte(globalYAML))
	if err != nil {
		t.Fatalf("load global config: %v", err)
	}
	trusted, err := LoadRepoFromBytes([]byte(trustedRepoYAML))
	if err != nil {
		t.Fatalf("load trusted repo config: %v", err)
	}
	pushed, err := LoadRepoFromBytes([]byte(pushedRepoYAML))
	if err != nil {
		t.Fatalf("load pushed repo config: %v", err)
	}
	return MergeForRemote(global, EffectiveRepoConfig(pushed, trusted, false), remote).Rebase.Strategy
}

// A repository that forbids force-pushes and cannot carry a .no-mistakes.yaml
// still needs the merge shape; the operator's matching repository_overrides
// entry is the only place that can select it, and it must reach that one
// repository and no other.
func TestRebaseStrategy_RepositoryOverrideAppliesToTheNamedRepositoryOnly(t *testing.T) {
	t.Parallel()
	const unset = unsetRebaseYAML
	const overrideMerge = `repository_overrides:
  https://github.com/acme/widget.git:
    rebase:
      strategy: merge
`
	const globalMergeOverrideRebase = `rebase:
  strategy: merge
repository_overrides:
  https://github.com/acme/widget.git:
    rebase:
      strategy: rebase
`

	for _, tc := range []struct {
		name   string
		global string
		remote string
		want   string
		why    string
	}{
		{"override selects merge for its repository", overrideMerge, "git@github.com:acme/widget.git", RebaseStrategyMerge, "the matching entry applies, across equivalent remote spellings"},
		{"other repositories keep the built-in default", overrideMerge, "https://github.com/acme/other.git", RebaseStrategyRebase, "an override never leaks to a repository it does not name"},
		{"override beats the global default", globalMergeOverrideRebase, "https://github.com/acme/widget", RebaseStrategyRebase, "a matching entry sits above the machine-wide default"},
		{"other repositories keep the global default", globalMergeOverrideRebase, "https://github.com/acme/other", RebaseStrategyMerge, "the machine-wide default still applies where no entry matches"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveRebaseStrategyForRemote(t, tc.global, unset, unset, tc.remote); got != tc.want {
				t.Fatalf("Rebase.Strategy = %q, want %q: %s", got, tc.want, tc.why)
			}
		})
	}
}

// The precedence matches the commit and pr.title_format overrides: the trusted
// repository config wins for the key it sets, then the matching machine-local
// entry, then the global value, then the built-in default. A pushed branch
// takes no part at any layer.
func TestRebaseStrategy_RepositoryOverridePrecedence(t *testing.T) {
	t.Parallel()
	const unset = unsetRebaseYAML
	const merge = "rebase:\n  strategy: merge\n"
	const rebase = "rebase:\n  strategy: rebase\n"
	const remote = "https://github.com/acme/widget.git"
	overrideWith := func(strategy string) string {
		return "repository_overrides:\n  " + remote + ":\n    rebase:\n      strategy: " + strategy + "\n"
	}

	for _, tc := range []struct {
		name                    string
		global, trusted, pushed string
		want                    string
		why                     string
	}{
		{"trusted repo rebase beats override merge", overrideWith("merge"), rebase, unset, RebaseStrategyRebase, "the maintainer of the repository has the last word"},
		{"trusted repo merge beats override rebase", overrideWith("rebase"), merge, unset, RebaseStrategyMerge, "an explicit trusted repo value wins in both directions"},
		{"pushed branch cannot undo the override", overrideWith("merge"), unset, rebase, RebaseStrategyMerge, "the setting stays trusted-only; a pushed branch is never a layer"},
		{"empty override keeps the lower layer", "rebase:\n  strategy: merge\n" + overrideWith(`""`), unset, unset, RebaseStrategyMerge, "an empty value means not set, as it does globally"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveRebaseStrategyForRemote(t, tc.global, tc.trusted, tc.pushed, remote); got != tc.want {
				t.Fatalf("Rebase.Strategy = %q, want %q: %s", got, tc.want, tc.why)
			}
		})
	}
}

func TestRebaseStrategy_RepositoryOverrideRejectsUnknownValue(t *testing.T) {
	t.Parallel()
	_, err := LoadGlobalFromBytes([]byte(`repository_overrides:
  https://github.com/acme/widget.git:
    rebase:
      strategy: merges
`))
	if err == nil {
		t.Fatal("expected an unknown repository_overrides rebase.strategy to fail the config closed")
	}
	for _, want := range []string{"repository_overrides.github.com/acme/widget", "rebase.strategy", `"merges"`} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %q", err, want)
		}
	}
}
