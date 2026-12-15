package repocheck_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kapetan-io/dispatch/internal/repocheck"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type result struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, root string, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := repocheck.Run(context.Background(), append([]string{"-root", root}, args...), repocheck.Options{Stdout: &stdout, Stderr: &stderr})
	return result{code, stdout.String(), stderr.String()}
}

func write(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
}

func hooksFile(command string) string {
	return `{"hooks":{"Notification":[{"hooks":[{"type":"command","command":"` + command + `"}]}]}}`
}

const guard = "command -v dispatch >/dev/null 2>&1 || exit 0; "

func TestAnUnknownCheckNameIsRefused(t *testing.T) {
	res := run(t, t.TempDir(), "nonsense")

	assert.Equal(t, 2, res.code)
	assert.Contains(t, res.stderr, `no check named "nonsense"`)
}

func TestHooksPassWhenEveryCommandIsGuardedAndEndsQuietly(t *testing.T) {
	root := t.TempDir()
	write(t, root, "hooks/hooks.json", hooksFile(guard+"dispatch wake 2>/dev/null; exit 0"))

	res := run(t, root, "hooks")

	assert.Equal(t, 0, res.code)
	assert.Empty(t, res.stdout)
}

func TestHooksAllowAnExecOfASubcommandThatNeverFails(t *testing.T) {
	root := t.TempDir()
	write(t, root, "hooks/hooks.json", hooksFile(guard+"exec dispatch record-stop"))

	assert.Equal(t, 0, run(t, root, "hooks").code)
}

func TestHooksReportACommandThatCanFailTheSession(t *testing.T) {
	for _, test := range []struct {
		name, command, want string
	}{
		{"noExit", guard + "dispatch wake 2>/dev/null", "can fail the session"},
		{"execOfAnotherSubcommand", guard + "exec dispatch ask", "can fail the session"},
		{"noGuard", "dispatch wake 2>/dev/null; exit 0", "must start with"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, "hooks/hooks.json", hooksFile(test.command))

			res := run(t, root, "hooks")

			assert.Equal(t, 1, res.code)
			assert.Contains(t, res.stdout, "hooks/hooks.json")
			assert.Contains(t, res.stdout, test.want)
		})
	}
}

func TestPluginManifestReportsANameThatDiffersFromTheMarketplace(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".claude-plugin/plugin.json", `{"name":"dispatch"}`)
	write(t, root, ".claude-plugin/marketplace.json", `{"name":"m","plugins":[{"name":"dispatcher","source":"./"}]}`)

	res := run(t, root, "plugin-manifest")

	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.stdout, `names the plugin "dispatcher" and plugin.json names it "dispatch"`)
}

func TestPluginManifestPassesWhenTheNamesMatch(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".claude-plugin/plugin.json", `{"name":"dispatch"}`)
	write(t, root, ".claude-plugin/marketplace.json", `{"name":"m","plugins":[{"name":"dispatch","source":"./"}]}`)

	assert.Equal(t, 0, run(t, root, "plugin-manifest").code)
}

func TestGeneratedFilesAreReportedWhenMissingAndRewrittenByUpdate(t *testing.T) {
	root := t.TempDir()

	res := run(t, root, "generated")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.stdout, "rules/config.schema.json is stale or missing")
	assert.Contains(t, res.stdout, "rules/types/dispatch.d.ts is stale or missing")

	require.Equal(t, 0, run(t, root, "-update", "generated").code)
	assert.Equal(t, 0, run(t, root, "generated").code)

	write(t, root, "rules/config.schema.json", "{}\n")
	res = run(t, root, "generated")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.stdout, "rules/config.schema.json is stale or missing")
	assert.NotContains(t, res.stdout, "dispatch.d.ts")
}

func configDoc(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "docs", "config.md"))
	require.NoError(t, err)
	return string(body)
}

func TestConfigReferencePassesForTheShippedDoc(t *testing.T) {
	root := t.TempDir()
	write(t, root, "docs/config.md", configDoc(t))

	res := run(t, root, "config-reference")

	assert.Equal(t, 0, res.code)
}

func TestConfigReferenceReportsASettingMissingFromTheBlock(t *testing.T) {
	root := t.TempDir()
	write(t, root, "docs/config.md", strings.Replace(configDoc(t), "max_in_progress = 4\n", "", 1))

	res := run(t, root, "config-reference")

	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.stdout, `does not list "dispatch.max_in_progress"`)
}

func TestConfigReferenceReportsADefaultThatDiffersFromTheCode(t *testing.T) {
	root := t.TempDir()
	write(t, root, "docs/config.md", strings.Replace(configDoc(t), "max_in_progress = 4\n", "max_in_progress = 9\n", 1))

	res := run(t, root, "config-reference")

	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.stdout, `shows "dispatch.max_in_progress" as 9, and the default is 4`)
}

func TestTestReadsReportsATestThatReadsARepoFileThatIsNotShippedProduct(t *testing.T) {
	root := t.TempDir()
	write(t, root, "hooks/hooks.json", "{}")
	write(t, root, "pkg/hooks_test.go", `package pkg_test

import "os"

func TestHooks(t *testing.T) {
	_, _ = os.ReadFile("../hooks/hooks.json")
}
`)

	res := run(t, root, "test-reads")

	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.stdout, "pkg/hooks_test.go:6: TestHooks reads hooks/hooks.json")
}

func TestTestReadsFollowsAPathThroughAVariableAndAJoin(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".github/workflows/ci.yml", "on: push")
	write(t, root, "pkg/flow_test.go", `package pkg_test

import (
	"os"
	"path/filepath"
)

func TestFlow(t *testing.T) {
	dir := filepath.Join("..", ".github", "workflows")
	_, _ = os.ReadFile(filepath.Join(dir, "ci.yml"))
}

func TestRange(t *testing.T) {
	for _, name := range []string{"../.github/workflows/ci.yml"} {
		_, _ = os.ReadFile(name)
	}
}
`)

	res := run(t, root, "test-reads")

	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.stdout, "TestFlow reads .github/workflows/ci.yml")
	assert.Contains(t, res.stdout, "TestRange reads .github/workflows/ci.yml")
}

func TestTestReadsAllowsGoSourceTestDataAndShippedProduct(t *testing.T) {
	root := t.TempDir()
	write(t, root, "pkg/testdata/case.txt", "x")
	write(t, root, "pkg/code.go", "package pkg")
	write(t, root, "rules/dispatch.ts", "x")
	write(t, root, "scripts/shims/claude", "x")
	write(t, root, "README.md", "x")
	write(t, root, "docs/config.md", "x")
	write(t, root, "pkg/ok_test.go", `package pkg_test

import (
	"os"
	"path/filepath"
)

func TestOK(t *testing.T) {
	_, _ = os.ReadFile("testdata/case.txt")
	_, _ = os.ReadFile("code.go")
	_, _ = os.ReadFile("../rules/dispatch.ts")
	_, _ = os.ReadFile("../scripts/shims/claude")
	_, _ = os.ReadFile("../README.md")
	_, _ = filepath.Glob("../docs/*.md")
	// A file the test itself wrote into its scratch directory is not a repo file.
	_, _ = os.ReadFile(filepath.Join(t.TempDir(), "hooks.json"))
}
`)

	res := run(t, root, "test-reads")

	assert.Equal(t, 0, res.code)
}

func TestTestReadsFollowsAConstantAtTheTopOfTheFileAndInTheFunction(t *testing.T) {
	root := t.TempDir()
	write(t, root, "hooks/hooks.json", "{}")
	write(t, root, "Makefile", "x")
	write(t, root, "pkg/const_test.go", `package pkg_test

import "os"

const hooks = "../hooks/hooks.json"

func TestTop(t *testing.T) {
	_, _ = os.ReadFile(hooks)
}

func TestLocal(t *testing.T) {
	const make = "../Makefile"
	_, _ = os.ReadFile(make)
}
`)

	res := run(t, root, "test-reads")

	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.stdout, "TestTop reads hooks/hooks.json")
	assert.Contains(t, res.stdout, "TestLocal reads Makefile")
}

func TestConfigReferenceReportsAFreeFormTableThatDiffersFromTheDefaults(t *testing.T) {
	root := t.TempDir()
	write(t, root, "docs/config.md", strings.Replace(configDoc(t), "# every setting at its default\n", "# every setting at its default\n[rules]\nstale_key = 1\n", 1))

	res := run(t, root, "config-reference")

	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.stdout, "differs from the defaults in a table of free-form keys")
}
