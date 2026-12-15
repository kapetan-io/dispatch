package repocheck

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// pluginManifest reports a plugin whose name differs between plugin.json and marketplace.json, or whose
// marketplace entry does not point at the repo root.
func pluginManifest(_ context.Context, root string, _ bool) ([]string, error) {
	var manifest, catalog struct {
		Name    string `json:"name"`
		Plugins []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"plugins"`
	}
	for file, into := range map[string]any{
		".claude-plugin/plugin.json":      &manifest,
		".claude-plugin/marketplace.json": &catalog,
	} {
		body, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(body, into); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
	}
	if len(catalog.Plugins) != 1 {
		return []string{fmt.Sprintf(".claude-plugin/marketplace.json lists %d plugins, and it must list the one in plugin.json", len(catalog.Plugins))}, nil
	}
	var problems []string
	if got := catalog.Plugins[0].Name; got != manifest.Name {
		problems = append(problems, fmt.Sprintf(".claude-plugin/marketplace.json names the plugin %q and plugin.json names it %q", got, manifest.Name))
	}
	if got := catalog.Plugins[0].Source; got != "./" {
		problems = append(problems, fmt.Sprintf(".claude-plugin/marketplace.json points the plugin at %q, and it must point at the repo root \"./\"", got))
	}
	return problems, nil
}
