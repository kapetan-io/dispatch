package repocheck

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/kapetan-io/dispatch/internal/config"
	"github.com/kapetan-io/dispatch/internal/environment"
)

const (
	configDoc       = "docs/config.md"
	referenceMarker = "# every setting at its default"
)

var tomlBlock = regexp.MustCompile("(?s)```toml\n(.*?)```")

// configReference reports a config setting that docs/config.md does not show at its default. No command prints the
// effective config, so it loads the reference block the way the config loader does and compares it to the loader's
// defaults, then checks that every setting of the config struct is named in the block or, for the rex and repo
// tables, in a table row.
func configReference(_ context.Context, root string, _ bool) ([]string, error) {
	body, err := os.ReadFile(filepath.Join(root, configDoc))
	if err != nil {
		return nil, err
	}
	var reference string
	for _, m := range tomlBlock.FindAllStringSubmatch(string(body), -1) {
		if strings.HasPrefix(m[1], referenceMarker) {
			reference = m[1]
		}
	}
	if reference == "" {
		return []string{fmt.Sprintf("%s has no toml block that starts with %q", configDoc, referenceMarker)}, nil
	}

	got, err := loadConfig(reference)
	if err != nil {
		return []string{fmt.Sprintf("%s: the reference block does not load: %v", configDoc, err)}, nil
	}
	want, err := loadConfig("")
	if err != nil {
		return nil, err
	}

	var problems []string
	// Repos have no default, so the reference shows one repo at its defaults.
	wantRepo := config.Repo{
		Path:                 environment.Process().ExpandHome("~/Development/dispatch"),
		OpenPRAs:             "open",
		IgnoreCommentAuthors: []string{},
		ApprovalChecks:       []string{},
	}
	problems = append(problems, differences(flatten(reflect.ValueOf(got.Repos["dispatch"]), "repos.dispatch."), flatten(reflect.ValueOf(wantRepo), "repos.dispatch."))...)
	// Writing [plugins.local] is what turns local tickets on, so On differs from the no-file default.
	got.Plugins.Local.On = false
	got.Repos, want.Repos = nil, nil
	problems = append(problems, differences(flatten(reflect.ValueOf(got), ""), flatten(reflect.ValueOf(want), ""))...)
	if !reflect.DeepEqual(got.Rules, want.Rules) || !reflect.DeepEqual(got.HTTP, want.HTTP) || !reflect.DeepEqual(got.Harness, want.Harness) {
		problems = append(problems, configDoc+": the reference block loads to a config that differs from the defaults in a table of free-form keys, such as [rules], [http] or [harness]")
	}

	var decoded config.Config
	meta, err := toml.Decode(reference, &decoded)
	if err != nil {
		return nil, err
	}
	documented := map[string]bool{}
	for _, key := range meta.Keys() {
		documented[key.String()] = true
	}
	for key := range flatten(reflect.ValueOf(config.Config{}), "") {
		// Rex excludes herdr, so its table cannot sit in the reference block and has its own section.
		if name, ok := strings.CutPrefix(key, "plugins.rex."); ok {
			if !strings.Contains(string(body), "| `"+name+"` |") {
				problems = append(problems, fmt.Sprintf("%s: the rex setting %q has no table row", configDoc, name))
			}
			continue
		}
		if !documented[key] {
			problems = append(problems, fmt.Sprintf("%s: the reference block does not list %q", configDoc, key))
		}
	}
	for key := range flatten(reflect.ValueOf(config.Repo{}), "repos.dispatch.") {
		if !documented[key] {
			problems = append(problems, fmt.Sprintf("%s: the reference block does not list %q", configDoc, key))
		}
		if !strings.Contains(string(body), "| `"+strings.TrimPrefix(key, "repos.dispatch.")+"` |") {
			problems = append(problems, fmt.Sprintf("%s: the repo setting %q has no table row", configDoc, strings.TrimPrefix(key, "repos.dispatch.")))
		}
	}
	slices.Sort(problems)
	return problems, nil
}

func loadConfig(text string) (config.Config, error) {
	dir, err := os.MkdirTemp("", "repocheck")
	if err != nil {
		return config.Config{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return config.Config{}, err
	}
	return config.Load(path, environment.Process(), []string{config.KindClaudeCode})
}

// flatten maps the dotted toml name of every leaf setting under v to its value. Struct fields with
// toml:"-" and map fields are not settings.
func flatten(v reflect.Value, prefix string) map[string]any {
	out := map[string]any{}
	typ := v.Type()
	for i := range typ.NumField() {
		field := typ.Field(i)
		tag, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
		if tag == "-" {
			continue
		}
		name := prefix + tag
		switch field.Type.Kind() {
		case reflect.Struct:
			for k, val := range flatten(v.Field(i), name+".") {
				out[k] = val
			}
		case reflect.Map:
		default:
			out[name] = v.Field(i).Interface()
		}
	}
	return out
}

func differences(got, want map[string]any) []string {
	var problems []string
	for key, value := range got {
		if !reflect.DeepEqual(value, want[key]) {
			problems = append(problems, fmt.Sprintf("%s: the reference block shows %q as %v, and the default is %v", configDoc, key, value, want[key]))
		}
	}
	return problems
}
