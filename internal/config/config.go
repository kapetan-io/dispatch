// Package config loads the dispatcher's settings from config.toml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/kapetan-io/dispatch/internal/environment"
	"github.com/kapetan-io/dispatch/internal/ticket"
)

var lastKey = regexp.MustCompile(`\(last key "([^"]*)"\)`)

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Pull request phases a repo can open its PRs in.
const (
	OpenPRAsOpen  = "open"
	OpenPRAsDraft = "draft"
)

// Config mirrors ~/.config/dispatch/config.toml. docs/config.md documents every field.
type Config struct {
	Dispatch Dispatch               `toml:"dispatch"`
	History  History                `toml:"history"`
	Repos    Repos                  `toml:"repos"`
	Plugins  Plugins                `toml:"plugins"`
	HTTP     map[string]HTTPService `toml:"http"`
	// Harness holds the [harness.<name>] tables. Rules name one as "harness.<name>"
	// and never see the tables themselves.
	Harness map[string]Harness `toml:"harness" ctx:"-"`
	// Rules is the user's own table. Dispatch never interprets it, apart from
	// the five keys `dispatch rules init` writes (see the accessors below).
	Rules Rules `toml:"rules"`
}

// Dispatch holds the settings of the dispatcher itself.
type Dispatch struct {
	// Rules is the directory of TypeScript rules.
	Rules         string   `toml:"rules"`
	MaxInProgress int      `toml:"max_in_progress"`
	Resync        Duration `toml:"resync"`
}

// History holds where and how long dispatch keeps its events.
type History struct {
	Dir    string   `toml:"dir"`
	Rotate Duration `toml:"rotate"`
	Keep   Duration `toml:"keep"`
}

// Plugins holds one table per plugin.
type Plugins struct {
	Linear    Linear    `toml:"linear"`
	Herdr     Herdr     `toml:"herdr"`
	Rex       Rex       `toml:"rex" ctx:"-"`
	Orca      Orca      `toml:"orca" ctx:"-"`
	GitHub    GitHub    `toml:"github"`
	Treehouse Treehouse `toml:"treehouse"`
	Notify    Notify    `toml:"notify"`
	Local     Local     `toml:"local"`
}

// Hosts that can run the workers.
const (
	HostTUI  = "tui"
	HostApp  = "app"
	HostRex  = "rex"
	HostOrca = "orca"
)

// Host is the host that runs the workers: Rex when [plugins.rex] is written, Orca when
// [plugins.orca] is, and otherwise the herdr product [plugins.herdr] names.
func (p Plugins) Host() string {
	switch {
	case p.Rex.On:
		return HostRex
	case p.Orca.On:
		return HostOrca
	}
	return p.Herdr.Host
}

// PluginRoot is the checkout workers load their plugin from, taken from the table of the host in use.
func (p Plugins) PluginRoot() string {
	switch {
	case p.Rex.On:
		return p.Rex.PluginRoot
	case p.Orca.On:
		return p.Orca.PluginRoot
	}
	return p.Herdr.PluginRoot
}

// Herdr is the herdr plugin's table.
type Herdr struct {
	// PluginRoot is the checkout of this repo that workers load their plugin from.
	PluginRoot string `toml:"plugin_root"`
	// Host is the herdr product that runs the workers, "tui" or "app". ctx.config leaves it
	// out, so a rule never sees which host runs a worker.
	Host string `toml:"host" ctx:"-"`
}

// Rex is the Rex plugin's table. Writing the table runs the workers in Rex.
type Rex struct {
	// On is true when config.toml has a [plugins.rex] table, empty or not.
	On bool `toml:"-" ctx:"-"`
	// PluginRoot is the checkout of this repo that workers load their plugin from, as under [plugins.herdr].
	PluginRoot string `toml:"plugin_root" ctx:"-"`
	// DeleteEmptySessions deletes a repo's Rex session when its last worker closes and nothing
	// else is in it. Unset, the emptied session stays.
	DeleteEmptySessions bool `toml:"delete_empty_sessions" ctx:"-"`
}

// Orca is the Orca plugin's table. Writing the table runs the workers in Orca.
type Orca struct {
	// On is true when config.toml has a [plugins.orca] table, empty or not.
	On bool `toml:"-" ctx:"-"`
	// PluginRoot is the checkout of this repo that workers load their plugin from, as under [plugins.herdr].
	PluginRoot string `toml:"plugin_root" ctx:"-"`
}

// GitHub is the GitHub plugin's table. It has no settings yet.
type GitHub struct{}

// Treehouse is the treehouse plugin's table. It has no settings yet.
type Treehouse struct{}

// Notify is the notify plugin's table. It has no settings yet.
type Notify struct{}

// Local is the local tickets plugin's table. Writing the table turns local tickets on.
type Local struct {
	// On is true when config.toml has a [plugins.local] table, empty or not.
	On bool `toml:"-" ctx:"-"`
	// Path is refused. The local tickets are in dispatch.db in the state directory, and a config
	// that sets Path fails with what to do, because a file there would be ignored silently.
	Path string `toml:"path" ctx:"-"`
}

// HTTPService is a service named for rules to call through ctx.http.
type HTTPService struct {
	BaseURL string `toml:"base_url"`
	// TokenCommand prints the token. ctx.config leaves it out, so a rule never sees how the token is found.
	TokenCommand string `toml:"token_command" ctx:"-"`
}

// Repo is the settings table of one repo, keyed by its Linear repo label.
type Repo struct {
	// Path is the local clone workers are launched from.
	Path string `toml:"path"`
	// OpenPRAs is the phase workers open this repo's PRs in, "open" or "draft".
	OpenPRAs             string   `toml:"open_pr_as"`
	IgnoreCommentAuthors []string `toml:"ignore_comment_authors"`
	IgnoreOptionalChecks bool     `toml:"ignore_optional_checks"`
	// ApprovalChecks names checks that pass only after a human approves the PR, such as Mergify's "Merge Protections".
	ApprovalChecks []string `toml:"approval_checks"`
	// AutoMerge makes dispatch merge a ready PR once a review approves its head commit.
	AutoMerge bool `toml:"auto_merge"`
	// GithubRemote names the remote of the clone whose GitHub repo this label stands for when rules
	// read the inbox. Unset means origin.
	GithubRemote string `toml:"github_remote,omitempty"`
	// Worker and Design name the harness table, as "harness.<name>", that this repo's build and
	// design workers launch on. Unset or empty means the [rules] value.
	Worker string `toml:"worker,omitempty"`
	Design string `toml:"design,omitempty"`
	// ReviewDir is a second clone of the same repo, with its own tree pool. Load adds it to Repos
	// as a repo of its own, labeled ReviewLabel(label). Unset or empty means none.
	ReviewDir string `toml:"review_dir,omitempty"`
	// reviewCloneOf is the label of the repo this entry is the review clone of, empty for a table
	// config.toml has. It is unexported so that neither TOML nor ctx.config ever carries it.
	reviewCloneOf string `toml:"-" ctx:"-"`
}

// ReviewSuffix ends the label of the review clone a review_dir makes.
const ReviewSuffix = "-review"

// ReviewLabel is the label of the review clone of the repo labeled label.
func ReviewLabel(label string) string {
	return label + ReviewSuffix
}

// ReviewCloneOf returns the label of the repo this entry is the review clone of, and false for a
// table config.toml has.
func (r Repo) ReviewCloneOf() (string, bool) {
	return r.reviewCloneOf, r.reviewCloneOf != ""
}

// DefaultGithubRemote is the remote an inbox item's repo is matched against when GithubRemote is unset.
const DefaultGithubRemote = "origin"

// ChosenRemote is the name of the remote to match inbox items against: GithubRemote, or origin when unset.
func (r Repo) ChosenRemote() string {
	if r.GithubRemote == "" {
		return DefaultGithubRemote
	}
	return r.GithubRemote
}

// Repos maps a repo label to its settings. It decodes itself so that every
// failure names the repo and the fix, which the generic decoder can't.
type Repos map[string]Repo

type Linear struct {
	// APIKeyCommand is a shell command that prints the Linear API key. It wins
	// over APIKeyKeychain, so a machine that forbids the keychain never touches it.
	APIKeyCommand  string   `toml:"api_key_command" ctx:"-"`
	APIKeyKeychain string   `toml:"api_key_keychain" ctx:"-"`
	Teams          []string `toml:"teams"`
	AILabel        string   `toml:"ai_label"`
	RepoLabelGroup string   `toml:"repo_label_group"`
	Statuses       Statuses `toml:"statuses"`
}

type Statuses struct {
	// Todo is the status of a child waiting for promotion. CloseParent is the
	// status a parent gets once its children are finished. BlockerDone is the
	// status a blocker must reach before its child is promoted, which is where
	// a merged PR leaves a ticket.
	Todo        string `toml:"todo"`
	CloseParent string `toml:"close_parent"`
	BlockerDone string `toml:"blocker_done"`
	InProgress  string `toml:"in_progress"`
	InReview    string `toml:"in_review"`
	NeedsHuman  string `toml:"needs_human"`
	// Finished lists the statuses of a finished ticket, whose worker and tree are
	// cleaned up. Paused lists the statuses of a ticket whose worker is stopped
	// and whose tree is returned once the worker is gone.
	Finished []string `toml:"finished"`
	Paused   []string `toml:"paused"`
}

// Table is the statuses [plugins.linear.statuses] names, each with the jobs it does, in the order
// the keys are documented. A status that two keys name, such as Done, does both jobs.
func (s Statuses) Table() ticket.Statuses {
	var out ticket.Statuses
	add := func(name string, job ticket.Job) {
		if name == "" {
			return
		}
		for i := range out {
			if out[i].Name == name {
				if !out[i].Does(job) {
					out[i].Jobs = append(out[i].Jobs, job)
				}
				return
			}
		}
		out = append(out, ticket.Status{Name: name, Jobs: []ticket.Job{job}})
	}
	add(s.Todo, ticket.Todo)
	add(s.InProgress, ticket.InProgress)
	add(s.InReview, ticket.InReview)
	add(s.NeedsHuman, ticket.NeedsHuman)
	add(s.CloseParent, ticket.CloseParent)
	add(s.BlockerDone, ticket.BlockerDone)
	for _, name := range s.Finished {
		add(name, ticket.Finished)
	}
	for _, name := range s.Paused {
		add(name, ticket.Paused)
	}
	return out
}

func defaults() Config {
	return Config{
		Dispatch: Dispatch{
			Rules:         "~/Development/dispatch/rules",
			MaxInProgress: 4,
			Resync:        Duration(5 * time.Minute),
		},
		History: History{
			Dir:    "~/.local/state/dispatch/events",
			Rotate: Duration(6 * time.Hour),
			Keep:   Duration(24 * time.Hour),
		},
		Plugins: Plugins{
			Herdr: Herdr{PluginRoot: "~/Development/dispatch", Host: HostTUI},
			Rex:   Rex{PluginRoot: "~/Development/dispatch"},
			Orca:  Orca{PluginRoot: "~/Development/dispatch"},
			Linear: Linear{
				APIKeyKeychain: "dispatch-linear-api-key",
				Teams:          []string{"ENG"},
				AILabel:        "ai",
				RepoLabelGroup: "repo",
				Statuses: Statuses{
					Todo:        "Todo",
					CloseParent: "Done",
					BlockerDone: "Done",
					InProgress:  "In Progress",
					InReview:    "In Review",
					NeedsHuman:  "Needs Human",
					Finished:    []string{"Done", "Canceled", "Duplicate"},
					Paused:      []string{"Backlog", "Todo"},
				},
			},
		},
	}
}

// Load reads path over the defaults and expands a leading ~ in every path to the HOME of env. It
// fails on a setting dispatch does not know, and on a harness table whose kind is not among kinds,
// the kinds of the harnesses the caller drives.
func Load(path string, env environment.Environment, kinds []string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("while reading config %s: %w", path, err)
	}
	return parse(string(data), path, env, kinds, true)
}

// Parse reads config text as Load reads a file. It accepts any harness kind and does not
// require the repos' clones to exist, because the text comes from history and a kind or
// clone may have left this dispatch since.
func Parse(text string, env environment.Environment) (Config, error) {
	return parse(text, "recorded in history", env, nil, false)
}

func parse(text, path string, env environment.Environment, kinds []string, checkPaths bool) (Config, error) {
	c := defaults()
	meta, err := toml.Decode(text, &c)
	if msg, ok := repoProblem(err); ok {
		return Config{}, fmt.Errorf("while reading config %s: %s", path, msg)
	}
	if err != nil {
		return Config{}, fmt.Errorf("while reading config %s: %w", path, err)
	}
	if meta.IsDefined("auto_merge") {
		return Config{}, fmt.Errorf("while reading config %s: auto_merge moved into each repo's table: set auto_merge = true under [repos.<label>]", path)
	}
	// A misspelled key would otherwise fall back to its default without a word.
	// Repos validates its own keys while decoding, and [rules] is the user's
	// own table, so neither's subkeys count.
	var unknown []string
	for _, key := range meta.Undecoded() {
		if key[0] != "repos" && key[0] != "rules" {
			unknown = append(unknown, key.String())
		}
	}
	if len(unknown) == 1 {
		return Config{}, fmt.Errorf("while reading config %s: unknown setting %s", path, unknown[0])
	}
	if len(unknown) > 1 {
		return Config{}, fmt.Errorf("while reading config %s: unknown settings:\n  %s", path, strings.Join(unknown, "\n  "))
	}
	if err := c.check(kinds); err != nil {
		return Config{}, fmt.Errorf("while reading config %s: %w", path, err)
	}
	c.Plugins.Local.On = meta.IsDefined("plugins", "local")
	c.Plugins.Rex.On = meta.IsDefined("plugins", "rex")
	c.Plugins.Orca.On = meta.IsDefined("plugins", "orca")
	var hosts []string
	for _, table := range []string{"rex", "herdr", "orca"} {
		if meta.IsDefined("plugins", table) {
			hosts = append(hosts, "plugins."+table)
		}
	}
	switch len(hosts) {
	case 2:
		return Config{}, fmt.Errorf("while reading config %s: %s and %s are both set, and dispatch runs its workers in one host: remove one of them", path, hosts[0], hosts[1])
	case 3:
		return Config{}, fmt.Errorf("while reading config %s: %s, %s and %s are all set, and dispatch runs its workers in one host: keep one of them", path, hosts[0], hosts[1], hosts[2])
	}
	c.Plugins.Local.Path = env.ExpandHome(c.Plugins.Local.Path)
	c.Plugins.Herdr.PluginRoot = env.ExpandHome(c.Plugins.Herdr.PluginRoot)
	c.Plugins.Rex.PluginRoot = env.ExpandHome(c.Plugins.Rex.PluginRoot)
	c.Plugins.Orca.PluginRoot = env.ExpandHome(c.Plugins.Orca.PluginRoot)
	c.Dispatch.Rules = env.ExpandHome(c.Dispatch.Rules)
	c.History.Dir = env.ExpandHome(c.History.Dir)
	for _, label := range c.Repos.Labels() {
		repo := c.Repos[label]
		repo.Path = env.ExpandHome(repo.Path)
		repo.ReviewDir = env.ExpandHome(repo.ReviewDir)
		c.Repos[label] = repo
	}
	if checkPaths {
		if err := c.Repos.checkReviewDirs(); err != nil {
			return Config{}, fmt.Errorf("while reading config %s: %w", path, err)
		}
	}
	c.Repos.AddReviewClones()
	if checkPaths {
		if err := c.Repos.checkPaths(); err != nil {
			return Config{}, fmt.Errorf("while reading config %s: %w", path, err)
		}
	}
	return c, nil
}

// check rejects values that decode but make no sense.
func (c Config) check(kinds []string) error {
	if c.History.Rotate <= 0 || c.History.Keep <= 0 {
		return errors.New("history.rotate and history.keep must be above zero")
	}
	for name, service := range c.HTTP {
		if service.BaseURL == "" {
			return fmt.Errorf("http.%s has no base_url", name)
		}
		if u, err := url.Parse(service.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
			u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(service.BaseURL, "#") {
			return fmt.Errorf("http.%s base_url must be an http or https URL with a host, no user, no query and no fragment, got %q", name, service.BaseURL)
		}
	}
	if h := c.Plugins.Herdr.Host; h != HostTUI && h != HostApp {
		return fmt.Errorf("plugins.herdr.host must be %q or %q, not %q", HostTUI, HostApp, h)
	}
	if err := c.Rules.check(); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(c.Harness)) {
		if err := c.Harness[name].check(name, kinds); err != nil {
			return err
		}
	}
	for _, role := range roles {
		if ref, _ := c.Rules[role].(string); ref != "" {
			if err := c.checkHarnessRef("rules."+role, ref); err != nil {
				return err
			}
		}
	}
	for _, label := range c.Repos.Labels() {
		repo := c.Repos[label]
		for i, ref := range []string{repo.Worker, repo.Design} {
			if ref == "" {
				continue
			}
			if err := c.checkHarnessRef("repos."+label+"."+roles[i], ref); err != nil {
				return err
			}
		}
	}
	return nil
}

// repoProblem extracts the message of a problem Repos found in a repo table.
// The decoder wraps it with a line number pointing at the [repos] header, which
// helps nobody, so Load prints the bare message. Decoder and syntax errors all
// start with "toml:", and Repos messages never do.
func repoProblem(err error) (string, bool) {
	var parse toml.ParseError
	if !errors.As(err, &parse) || parse.LastKey != "repos" || strings.HasPrefix(parse.Message, "toml:") {
		return "", false
	}
	return parse.Message, true
}

// Find returns the table a ticket's repo label names and the table's own
// spelling of it. A table spelled exactly like the label wins over one that
// differs only in case.
func (r Repos) Find(label string) (string, Repo, bool) {
	if repo, ok := r[label]; ok {
		return label, repo, true
	}
	for _, name := range r.Labels() {
		if strings.EqualFold(name, label) {
			return name, r[name], true
		}
	}
	return "", Repo{}, false
}

// Labels returns the repo labels in sorted order.
func (r Repos) Labels() []string {
	labels := make([]string, 0, len(r))
	for label := range r {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	return labels
}

// UnmarshalTOML decodes the [repos] table. Each entry must be a table, and
// Load's error names the repo and what to write instead.
func (r *Repos) UnmarshalTOML(data any) error {
	entries, ok := data.(map[string]any)
	if !ok {
		return fmt.Errorf("[repos] must hold one [repos.<label>] table per repo")
	}
	*r = Repos{}
	labels := make([]string, 0, len(entries))
	for label := range entries {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	for _, label := range labels {
		table, ok := entries[label].(map[string]any)
		if !ok {
			if path, isString := entries[label].(string); isString {
				return fmt.Errorf("[repos] entry %q must be a table: write [repos.%s] with path = %q", label, label, path)
			}
			return fmt.Errorf("[repos] entry %q must be a table: write [repos.%s] with a path", label, label)
		}
		repo, err := decodeRepo(label, table)
		if err != nil {
			return err
		}
		(*r)[label] = repo
	}
	return nil
}

// decodeRepo reads one repo table by encoding it back to TOML and decoding it
// into Repo, so the decoder's type checks apply to every key.
func decodeRepo(label string, table map[string]any) (Repo, error) {
	repo := Repo{OpenPRAs: OpenPRAsOpen, IgnoreCommentAuthors: []string{}, ApprovalChecks: []string{}}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(table); err != nil {
		return Repo{}, fmt.Errorf("repos.%s: %v", label, err)
	}
	meta, err := toml.Decode(buf.String(), &repo)
	if err != nil {
		msg := err.Error()
		key := ""
		if m := lastKey.FindStringSubmatch(msg); m != nil {
			key = "." + m[1]
		}
		if i := strings.Index(msg, "): "); i >= 0 {
			msg = msg[i+3:]
		}
		return Repo{}, fmt.Errorf("repos.%s%s: %s", label, key, msg)
	}
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return Repo{}, fmt.Errorf("unknown setting repos.%s.%s: remove it or fix the spelling", label, unknown[0])
	}
	if repo.Path == "" {
		return Repo{}, fmt.Errorf("repos.%s has no path: add path = \"<clone directory>\" under [repos.%s]", label, label)
	}
	if repo.OpenPRAs != OpenPRAsOpen && repo.OpenPRAs != OpenPRAsDraft {
		return Repo{}, fmt.Errorf("repos.%s.open_pr_as must be %q or %q, not %q", label, OpenPRAsOpen, OpenPRAsDraft, repo.OpenPRAs)
	}
	return repo, nil
}

// checkPaths fails when two repos share a path, compared as written after
// cleaning. Symlinks are not resolved, since a path may not exist yet and the
// same config must load on a machine that hasn't cloned the repos.
func (r Repos) checkPaths() error {
	owner := map[string]string{}
	for _, label := range r.Labels() {
		path := filepath.Clean(r[label].Path)
		if first, ok := owner[path]; ok {
			return fmt.Errorf("repos.%s and repos.%s have the same path %s: give each repo its own clone", first, label, path)
		}
		owner[path] = label
	}
	return nil
}

// AddReviewClones adds a repo to r for each review_dir: labeled ReviewLabel of its repo's label,
// with the review_dir as its path and every other setting copied from its repo except review_dir.
// A table already under that label wins. Load refuses that config, so only Parse, reading
// history, and a rule scenario meet one. Review clones added before are dropped first, so a repo that no
// longer sets review_dir loses its clone.
func (r Repos) AddReviewClones() {
	for label, repo := range r {
		if _, ok := repo.ReviewCloneOf(); ok {
			delete(r, label)
		}
	}
	for _, label := range r.Labels() {
		repo := r[label]
		if repo.ReviewDir == "" {
			continue
		}
		review := ReviewLabel(label)
		if _, ok := r[review]; ok {
			continue
		}
		clone := repo
		clone.Path, clone.ReviewDir, clone.reviewCloneOf = repo.ReviewDir, "", label
		clone.IgnoreCommentAuthors = slices.Clone(repo.IgnoreCommentAuthors)
		clone.ApprovalChecks = slices.Clone(repo.ApprovalChecks)
		r[review] = clone
	}
}

// checkReviewDirs refuses a review_dir that would make a review clone dispatch can't keep apart
// from another repo: one that shares a clone, one that shares its repo's pool, or one whose label
// a table already holds. Paths compare as written after cleaning, as checkPaths does. checkPaths
// would also refuse a shared clone once AddReviewClones has run, but its message names two repo
// tables where this one names the review_dir.
func (r Repos) checkReviewDirs() error {
	owner := map[string]string{}
	for _, label := range r.Labels() {
		owner[filepath.Clean(r[label].Path)] = "repos." + label + ".path"
	}
	for _, label := range r.Labels() {
		repo := r[label]
		if repo.ReviewDir == "" {
			continue
		}
		dir := filepath.Clean(repo.ReviewDir)
		if first, ok := owner[dir]; ok {
			return fmt.Errorf("repos.%s.review_dir and %s are the same directory %s: give the review clone its own directory", label, first, dir)
		}
		owner[dir] = "repos." + label + ".review_dir"
		if name := filepath.Base(dir); name == filepath.Base(filepath.Clean(repo.Path)) {
			return fmt.Errorf("repos.%s.review_dir %s has the same directory name as repos.%s.path, and treehouse names a pool by directory name and origin, so both clones would share one pool: give the review clone another directory name, such as %s%s", label, dir, label, name, ReviewSuffix)
		}
		if table, _, ok := r.Find(ReviewLabel(label)); ok {
			return fmt.Errorf("repos.%s.review_dir names a review clone labeled %s, and [repos.%s] already holds that label: rename that table or remove review_dir", label, ReviewLabel(label), table)
		}
	}
	return nil
}

// Encode writes the repo as the TOML table [repos.<label>], in a form Load accepts.
func (r Repo) Encode(label string) (string, error) {
	var buf bytes.Buffer
	if !bareKey.MatchString(label) {
		label = strconv.Quote(label)
	}
	buf.WriteString("[repos." + label + "]\n")
	enc := toml.NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(r); err != nil {
		return "", err
	}
	return buf.String(), nil
}
