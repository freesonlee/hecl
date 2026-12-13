package lang

// Kind says how a YAML value of an argument is written.
type Kind int

const (
	Value Kind = iota // data; "${...}" marks an expression
	Ref               // strings are references/expressions, with or without ${}
	Type              // a type constraint
)

// Block describes what may appear inside an HCL block.
type Block struct {
	Attrs    map[string]Kind
	Blocks   map[string]*Nested
	ReadOnly map[string]bool
	Open     bool // any other key is an argument
}

// Nested is a child block and how many labels it takes.
type Nested struct {
	Labels int
	Body   *Block
}

func open() *Block { return &Block{Open: true} }

func block(body *Block) *Nested          { return &Nested{Body: body} }
func labeled(n int, body *Block) *Nested { return &Nested{Labels: n, Body: body} }
func attrs(m map[string]Kind) *Block     { return &Block{Attrs: m} }
func openWith(m map[string]Kind) *Block  { return &Block{Attrs: m, Open: true} }

func (b *Block) clone() *Block {
	n := &Block{Attrs: map[string]Kind{}, Blocks: map[string]*Nested{}, ReadOnly: b.ReadOnly, Open: b.Open}
	for k, v := range b.Attrs {
		n.Attrs[k] = v
	}
	for k, v := range b.Blocks {
		n.Blocks[k] = v
	}
	return n
}

var (
	connectionBlock  = open()
	provisionerBlock = &Block{
		Open:   true,
		Attrs:  map[string]Kind{"when": Ref, "on_failure": Ref, "depends_on": Ref},
		Blocks: map[string]*Nested{"connection": block(connectionBlock)},
	}
	conditionBlock = open()
)

// WithMeta adds the meta-arguments of resource, data and ephemeral blocks to a
// provider schema body.
func WithMeta(body *Block) *Block {
	n := body.clone()
	n.Attrs["count"] = Value
	n.Attrs["for_each"] = Value
	n.Attrs["depends_on"] = Ref
	n.Attrs["provider"] = Ref
	for k := range n.Attrs {
		delete(n.ReadOnly, k)
	}
	n.Blocks["lifecycle"] = block(&Block{
		Attrs: map[string]Kind{
			"create_before_destroy": Value, "prevent_destroy": Value, "enabled": Value,
			"ignore_changes": Ref, "replace_triggered_by": Ref, "destroy": Value,
		},
		Blocks: map[string]*Nested{"precondition": block(conditionBlock), "postcondition": block(conditionBlock)},
	})
	n.Blocks["connection"] = block(connectionBlock)
	n.Blocks["provisioner"] = labeled(1, provisionerBlock)
	return n
}

// ProviderMeta adds the meta-arguments of a provider block.
func ProviderMeta(body *Block) *Block {
	n := body.clone()
	n.Attrs["alias"] = Value
	n.Attrs["version"] = Value
	n.Attrs["for_each"] = Value // OpenTofu
	return n
}

var (
	variableBlock = &Block{
		Attrs: map[string]Kind{
			"type": Type, "default": Value, "description": Value, "sensitive": Value,
			"nullable": Value, "ephemeral": Value, "deprecated": Value,
		},
		Blocks: map[string]*Nested{"validation": block(open())},
	}
	outputBlock = &Block{
		Attrs: map[string]Kind{
			"value": Value, "description": Value, "sensitive": Value, "ephemeral": Value,
			"depends_on": Ref, "deprecated": Value,
		},
		Blocks: map[string]*Nested{"precondition": block(conditionBlock)},
	}
	moduleBlock = openWith(map[string]Kind{"providers": Ref, "depends_on": Ref})

	// encryption is OpenTofu's state and plan encryption.
	encryptionTarget = &Block{
		Open:   true,
		Attrs:  map[string]Kind{"method": Ref},
		Blocks: map[string]*Nested{"fallback": block(openWith(map[string]Kind{"method": Ref}))},
	}
	encryptionBlock = &Block{Blocks: map[string]*Nested{
		"key_provider": labeled(2, open()),
		"method":       labeled(2, openWith(map[string]Kind{"keys": Ref})),
		"state":        block(encryptionTarget),
		"plan":         block(encryptionTarget),
		"remote_state_data_sources": block(&Block{Blocks: map[string]*Nested{
			"default":                  block(encryptionTarget),
			"remote_state_data_source": labeled(1, encryptionTarget),
		}}),
	}}
	terraformBlock = &Block{
		Attrs: map[string]Kind{"required_version": Value, "experiments": Ref},
		Blocks: map[string]*Nested{
			"required_providers": block(openWith(nil)),
			"backend":            labeled(1, &Block{Open: true, Blocks: map[string]*Nested{"workspaces": block(open()), "assume_role": block(open())}}),
			"cloud":              block(&Block{Open: true, Blocks: map[string]*Nested{"workspaces": block(open())}}),
			"provider_meta":      labeled(1, open()),
			"encryption":         block(encryptionBlock),
		},
	}
	checkBlock = &Block{Blocks: map[string]*Nested{
		"data":   labeled(2, WithMeta(open())),
		"assert": block(conditionBlock),
	}}
	importBlock  = attrs(map[string]Kind{"to": Ref, "id": Value, "for_each": Value, "provider": Ref, "identity": Value})
	movedBlock   = attrs(map[string]Kind{"from": Ref, "to": Ref})
	removedBlock = &Block{
		Attrs: map[string]Kind{"from": Ref},
		Blocks: map[string]*Nested{
			"lifecycle":   block(attrs(map[string]Kind{"destroy": Value})),
			"provisioner": labeled(1, provisionerBlock),
			"connection":  block(connectionBlock),
		},
	}
)
