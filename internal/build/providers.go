package build

import (
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"strings"

	"github.com/freesonlee/hecl/internal/lang"
	"github.com/freesonlee/hecl/internal/schema"
)

// ProviderAddress expands a short provider source to host/namespace/type.
func ProviderAddress(source, local string, eng schema.Engine) string {
	if source == "" {
		source = "hashicorp/" + local
	}
	switch strings.Count(source, "/") {
	case 0:
		source = eng.DefaultHost() + "/hashicorp/" + source
	case 1:
		source = eng.DefaultHost() + "/" + source
	}
	return strings.ToLower(source)
}

// schemas answers the emitter's questions for one module.
type schemas struct {
	store *schema.Store
	eng   schema.Engine
	scope *scope
	locks map[string]string
}

var builtins = map[string]bool{"resource.terraform_data": true, "data.terraform_remote_state": true}

func (s schemas) load(local string) (*schema.Provider, string, string, error) {
	req := s.scope.providers[local]
	addr := ProviderAddress(req.source, local, s.eng)
	locked := s.locks[addr]
	if rest, ok := strings.CutPrefix(addr, "registry.opentofu.org/"); ok && locked == "" {
		// OpenTofu carries over versions pinned by a Terraform lock file.
		locked = s.locks["registry.terraform.io/"+rest]
	}
	p, v, err := s.store.Get(schema.Request{Source: addr, Constraint: req.constraint, Locked: locked})
	return p, addr, v, err
}

// Lookup returns the raw schema block of a resource, data source or provider.
func (s schemas) Lookup(kind, typ, provider string) (*schema.Block, error) {
	local, _, _ := strings.Cut(provider, ".")
	if local == "" {
		local, _, _ = strings.Cut(typ, "_")
	}
	p, addr, v, err := s.load(local)
	if err != nil {
		return nil, err
	}
	if kind == "provider" {
		return p.Provider.Block, nil
	}
	set := map[string]map[string]schema.Resource{"resource": p.Resources, "data": p.Data, "ephemeral": p.Ephemeral}[kind]
	r, ok := set[typ]
	if !ok {
		return nil, fmt.Errorf("provider %s %s has no %s type %q", addr, v, kind, typ)
	}
	return r.Block, nil
}

func (s schemas) Block(kind, typ, provider string) (*lang.Block, error) {
	if builtins[kind+"."+typ] {
		return &lang.Block{Open: true}, nil
	}
	b, err := s.Lookup(kind, typ, provider)
	if err != nil {
		return nil, err
	}
	return convertBlock(b), nil
}

func convertBlock(b *schema.Block) *lang.Block {
	out := &lang.Block{Attrs: map[string]lang.Kind{}, Blocks: map[string]*lang.Nested{}, ReadOnly: map[string]bool{}}
	if b == nil {
		return out
	}
	for name, a := range b.Attributes {
		if a.Computed && !a.Optional && !a.Required {
			out.ReadOnly[name] = true
			continue
		}
		out.Attrs[name] = lang.Value
	}
	for name, t := range b.BlockTypes {
		n := &lang.Nested{Body: convertBlock(t.Block)}
		if t.Nesting == "map" {
			n.Labels = 1
		}
		out.Blocks[name] = n
	}
	return out
}

// LookupSchema finds a resource or data source schema for the project in src.
func LookupSchema(store *schema.Store, eng schema.Engine, src, typ string, isData bool) (*schema.Block, error) {
	b := &builder{Options: Options{Src: src, Engine: eng}, seen: map[string]bool{}}
	abs, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	b.Src = abs
	all, locks := newScope(), map[string]string{}
	err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if path != abs && b.skipDir(path, d.Name()) {
			return fs.SkipDir
		}
		maps.Copy(all.providers, b.declared(path).providers)
		maps.Copy(locks, schema.ReadLock(filepath.Join(path, ".terraform.lock.hcl")))
		return nil
	})
	if err != nil {
		return nil, err
	}
	kind := "resource"
	if isData {
		kind = "data"
	}
	return schemas{store: store, eng: eng, scope: all, locks: locks}.Lookup(kind, typ, "")
}
