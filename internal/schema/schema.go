// Package schema fetches provider schemas with OpenTofu or Terraform and keeps
// them in a per-user cache.
package schema

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Engine is the CLI used to fetch schemas.
type Engine struct {
	Name string // "tofu" or "terraform"
	Path string
}

// DefaultHost is the registry implied by a short provider source.
func (e Engine) DefaultHost() string {
	if e.Name == "tofu" {
		return "registry.opentofu.org"
	}
	return "registry.terraform.io"
}

// Provider is a parsed provider schema.
type Provider struct {
	Provider struct {
		Block *Block `json:"block"`
	} `json:"provider"`
	Resources map[string]Resource `json:"resource_schemas"`
	Data      map[string]Resource `json:"data_source_schemas"`
	Ephemeral map[string]Resource `json:"ephemeral_resource_schemas"`
}

type Resource struct {
	Block *Block `json:"block"`
}

type Block struct {
	Attributes map[string]*Attribute `json:"attributes"`
	BlockTypes map[string]*BlockType `json:"block_types"`
}

type Attribute struct {
	Type       json.RawMessage `json:"type"`
	NestedType json.RawMessage `json:"nested_type"`
	Required   bool            `json:"required"`
	Optional   bool            `json:"optional"`
	Computed   bool            `json:"computed"`
}

type BlockType struct {
	Nesting  string `json:"nesting_mode"`
	Block    *Block `json:"block"`
	MinItems int    `json:"min_items"`
	MaxItems int    `json:"max_items"`
}

// Request asks for one provider.
type Request struct {
	Source     string // host/namespace/type
	Constraint string // version constraint, may be empty
	Locked     string // exact version from a lock file, may be empty
}

// Store is the user-level cache.
type Store struct {
	Dir     string
	Engine  func() (Engine, error)
	Offline bool
	Log     func(string)

	mu     sync.Mutex
	loaded map[string]*Provider
}

// CacheDir is $HECL_CACHE_DIR, or "hecl" in the user's cache directory.
func CacheDir() (string, error) {
	if d := os.Getenv("HECL_CACHE_DIR"); d != "" {
		return filepath.Abs(d)
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "hecl"), nil
}

// Get returns the schema for r, downloading it if needed.
func (s *Store) Get(r Request) (*Provider, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.Dir, "schemas", filepath.FromSlash(r.Source))
	v := r.Locked
	if v == "" {
		var err error
		if v, err = newestCached(dir, r.Constraint); err != nil {
			return nil, "", fmt.Errorf("provider %s: %w", r.Source, err)
		}
	}
	if v != "" {
		p, err := s.load(filepath.Join(dir, v+".json"))
		if err == nil {
			return p, v, nil
		}
		if !os.IsNotExist(err) {
			return nil, "", fmt.Errorf("cached schema of %s %s is unreadable: %w", r.Source, v, err)
		}
	}
	if s.Offline {
		return nil, "", fmt.Errorf("provider %s %s is not in the schema cache and --offline is set", r.Source, firstOf(r.Locked, r.Constraint))
	}
	v, err := s.fetch(r, dir)
	if err != nil {
		return nil, "", fmt.Errorf("fetching the schema of %s: %w", r.Source, err)
	}
	p, err := s.load(filepath.Join(dir, v+".json"))
	return p, v, err
}

func firstOf(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return "(any version)"
}

func newestCached(dir, constraint string) (string, error) {
	var cons version.Constraints
	if constraint != "" {
		c, err := version.NewConstraint(constraint)
		if err != nil {
			return "", fmt.Errorf("bad version constraint %q: %w", constraint, err)
		}
		cons = c
	}
	entries, _ := os.ReadDir(dir)
	var best *version.Version
	name := ""
	for _, e := range entries {
		n, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		v, err := version.NewVersion(n)
		if err != nil || (cons != nil && !cons.Check(v)) || (cons == nil && v.Prerelease() != "") {
			continue
		}
		if best == nil || v.GreaterThan(best) {
			best, name = v, n
		}
	}
	return name, nil
}

func (s *Store) load(path string) (*Provider, error) {
	if p := s.loaded[path]; p != nil {
		return p, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p := &Provider{}
	if err := json.Unmarshal(data, p); err != nil {
		return nil, err
	}
	if s.loaded == nil {
		s.loaded = map[string]*Provider{}
	}
	s.loaded[path] = p
	return p, nil
}

// fetch runs "init" and "providers schema -json" in a scratch directory.
func (s *Store) fetch(r Request, dir string) (string, error) {
	eng, err := s.Engine()
	if err != nil {
		return "", err
	}
	work, err := os.MkdirTemp("", "hecl-schema-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)

	want := firstOf(r.Locked, r.Constraint)
	name := r.Source[strings.LastIndex(r.Source, "/")+1:]
	cfg := fmt.Sprintf("terraform {\n  required_providers {\n    %s = {\n      source = %q\n", name, r.Source)
	if v := r.Locked; v != "" {
		cfg += fmt.Sprintf("      version = %q\n", "= "+v)
	} else if r.Constraint != "" {
		cfg += fmt.Sprintf("      version = %q\n", r.Constraint)
	}
	cfg += "    }\n  }\n}\n"
	if err := os.WriteFile(filepath.Join(work, "main.tf"), []byte(cfg), 0o644); err != nil {
		return "", err
	}

	env := os.Environ()
	if os.Getenv("TF_PLUGIN_CACHE_DIR") == "" {
		plugins := filepath.Join(s.Dir, "plugins")
		if err := os.MkdirAll(plugins, 0o755); err != nil {
			return "", err
		}
		env = append(env, "TF_PLUGIN_CACHE_DIR="+plugins)
	}
	env = append(env, "TF_PLUGIN_CACHE_MAY_BREAK_DEPENDENCY_LOCK_FILE=1", "TF_IN_AUTOMATION=1", "TF_DATA_DIR=.terraform")
	run := func(args ...string) ([]byte, error) {
		cmd := exec.Command(eng.Path, args...)
		cmd.Dir, cmd.Env = work, env
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w\n%s", eng.Name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()+string(out)))
		}
		return out, nil
	}
	if s.Log != nil {
		s.Log(fmt.Sprintf("downloading schema: %s %s (with %s)", r.Source, want, eng.Name))
	}
	if _, err := run("init", "-backend=false", "-input=false", "-no-color"); err != nil {
		return "", err
	}
	locked := ReadLock(filepath.Join(work, ".terraform.lock.hcl"))
	v := locked[r.Source]
	if v == "" {
		return "", fmt.Errorf("%s did not record a version for %s", eng.Name, r.Source)
	}
	out, err := run("providers", "schema", "-json")
	if err != nil {
		return "", err
	}
	var all struct {
		Schemas map[string]json.RawMessage `json:"provider_schemas"`
	}
	if err := json.Unmarshal(out, &all); err != nil {
		return "", err
	}
	raw := all.Schemas[r.Source]
	if raw == nil {
		return "", fmt.Errorf("%s returned no schema for %s", eng.Name, r.Source)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	return v, os.Rename(tmp.Name(), filepath.Join(dir, v+".json"))
}

// ReadLock returns provider address -> version from a dependency lock file.
func ReadLock(path string) map[string]string {
	out := map[string]string{}
	f, diags := hclparse.NewParser().ParseHCLFile(path)
	if diags.HasErrors() {
		return out
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return out
	}
	for _, b := range body.Blocks {
		if b.Type != "provider" || len(b.Labels) != 1 {
			continue
		}
		if a := b.Body.Attributes["version"]; a != nil {
			if v, d := a.Expr.Value(nil); !d.HasErrors() && v.Type() == cty.String {
				out[b.Labels[0]] = v.AsString()
			}
		}
	}
	return out
}
