package modelgateway

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// SetTargets makes a model of the gateway's table, or gives one its targets in a new order (issue #2868): the
// owner's combo, a bare name served from each target in turn, as 9router-go's dashboard makes and edits a combo
// (internal/handlers/dashboard/combos.go) and OmniRoute's (src/app/(dashboard)/dashboard/combos/page.tsx). The rest
// of an existing model's YAML, its attributes, stays as it is, as SetAttributes keeps its targets. A new name is bare
// (ApplyModel); a subscription's own model has no row to give targets to.
func (s *Service) SetTargets(ctx context.Context, name string, targets []Target) (Model, error) {
	named, err := yaml.Marshal(map[string]string{"name": name})
	if err != nil {
		return Model{}, fmt.Errorf("encoding the name of model %q: %w", name, err)
	}

	source := string(named)

	m, err := s.GetModel(ctx, name)

	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return Model{}, err
	case m.InTable():
		source = m.Source
	default:
		return Model{}, fmt.Errorf("%w: model %q is a subscription's, served with no row in the gateway's table",
			ErrInvalid, name)
	}

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(source), &doc); err != nil || len(doc.Content) != 1 ||
		doc.Content[0].Kind != yaml.MappingNode {
		return Model{}, fmt.Errorf("reading the YAML of model %q: %w", name, errors.Join(ErrInvalid, err))
	}

	type target struct {
		Provider string `yaml:"provider"`
		Model    string `yaml:"model"`
	}

	list := make([]target, 0, len(targets))
	for _, t := range targets {
		list = append(list, target{Provider: t.Provider, Model: t.UpstreamModel})
	}

	var set yaml.Node
	if err := set.Encode(map[string][]target{"targets": list}); err != nil {
		return Model{}, fmt.Errorf("encoding the targets of model %q: %w", name, err)
	}

	root := doc.Content[0]

	kept := make([]*yaml.Node, 0, len(root.Content))
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "targets" {
			kept = append(kept, root.Content[i], root.Content[i+1])
		}
	}

	root.Content = append(kept, set.Content...)

	var out strings.Builder

	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)

	if err := errors.Join(enc.Encode(&doc), enc.Close()); err != nil {
		return Model{}, fmt.Errorf("encoding model %q: %w", name, err)
	}

	return s.ApplyModel(ctx, out.String())
}
