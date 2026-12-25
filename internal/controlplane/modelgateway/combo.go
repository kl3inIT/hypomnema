package modelgateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// SetTargets makes a model of the gateway's table, or gives one its targets in a new order (issue #2868): the
// owner's combo, a bare name served from each target in turn, as 9router-go's dashboard makes and edits a combo
// (internal/handlers/dashboard/combos.go) and OmniRoute's (src/app/(dashboard)/dashboard/combos/page.tsx). The rest
// of an existing model's YAML, its attributes, stays as it is, as SetAttributes keeps its targets. A new name is bare
// (ApplyModel); a subscription's own model has no row to give targets to.
func (s *Service) SetTargets(ctx context.Context, name string, targets []Target) (Model, error) {
	return s.editModel(ctx, name, []string{"targets"}, targetsKey(targets), func(m Model, err error) (string, error) {
		switch {
		case errors.Is(err, ErrNotFound):
			return namedSource(name)
		case err != nil:
			return "", err
		case !m.InTable():
			return "", fmt.Errorf("%w: model %q is a subscription's, served with no row in the gateway's table",
				ErrInvalid, name)
		default:
			return m.Source, nil
		}
	})
}

// CreateTargets makes a combo under a name the table does not hold, ErrConflict when it does (issue #2923), as
// OmniRoute's POST /api/combos refuses a taken name. The write itself checks it, so of two creates at once one is
// refused; unlike editModel it never tries again, which would replace the other's combo.
func (s *Service) CreateTargets(ctx context.Context, name string, targets []Target) (Model, error) {
	source, err := namedSource(name)
	if err != nil {
		return Model{}, err
	}

	if source, err = replaceKeys(source, nil, targetsKey(targets)); err != nil {
		return Model{}, fmt.Errorf("writing the YAML of model %q: %w", name, err)
	}

	noRow := ""

	m, err := s.applyModel(ctx, source, &noRow)
	if errors.Is(err, errModelChanged) {
		return Model{}, fmt.Errorf("%w: a model named %q exists", ErrConflict, name)
	}

	return m, err
}

func namedSource(name string) (string, error) {
	named, err := yaml.Marshal(map[string]string{"name": name})
	if err != nil {
		return "", fmt.Errorf("encoding the name of model %q: %w", name, err)
	}

	return string(named), nil
}

// targetsKey is the targets key of a model's YAML.
func targetsKey(targets []Target) any {
	type target struct {
		Provider string `yaml:"provider"`
		Model    string `yaml:"model"`
	}

	list := make([]target, 0, len(targets))
	for _, t := range targets {
		list = append(list, target{Provider: t.Provider, Model: t.UpstreamModel})
	}

	return map[string][]target{"targets": list}
}

// errModelChanged says a model's YAML is not the one an edit was made from.
var errModelChanged = errors.New("the model changed meanwhile")

// editModel replaces keys of a model's YAML by the fields of set and applies it. sourceOf gives the YAML to edit, from
// GetModel's answer. The YAML is stored only while the table still holds the one that was edited, else the edit is made
// again on the new one, so overlapping edits are both kept (issue #2872), as Kubernetes clients repeat an update that
// met a conflict (client-go util/retry/util.go, RetryOnConflict). The targets are checked outside the write, since the
// check reads providers through the database's one writing connection.
func (s *Service) editModel(
	ctx context.Context, name string, keys []string, set any, sourceOf func(m Model, err error) (string, error),
) (Model, error) {
	for {
		m, err := s.GetModel(ctx, name)

		source, err := sourceOf(m, err)
		if err != nil {
			return Model{}, err
		}

		edited, err := replaceKeys(source, keys, set)
		if err != nil {
			return Model{}, fmt.Errorf("editing the YAML of model %q: %w", name, err)
		}

		out, err := s.applyModel(ctx, edited, &m.Source)
		if errors.Is(err, errModelChanged) && ctx.Err() == nil {
			continue
		}

		return out, err
	}
}

// replaceKeys is a YAML mapping with the keys taken out and the fields of set put at its end.
func replaceKeys(source string, keys []string, set any) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(source), &doc); err != nil || len(doc.Content) != 1 ||
		doc.Content[0].Kind != yaml.MappingNode {
		return "", errors.Join(ErrInvalid, err)
	}

	var fields yaml.Node
	if err := fields.Encode(set); err != nil {
		return "", fmt.Errorf("encoding the new values: %w", err)
	}

	root := doc.Content[0]

	kept := make([]*yaml.Node, 0, len(root.Content))
	for i := 0; i+1 < len(root.Content); i += 2 {
		if !slices.Contains(keys, root.Content[i].Value) {
			kept = append(kept, root.Content[i], root.Content[i+1])
		}
	}

	anchors := map[*yaml.Node]*yaml.Node{}
	for _, n := range kept {
		moveAnchors(n, anchors)
	}

	root.Content = append(kept, fields.Content...)

	var out strings.Builder

	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)

	if err := errors.Join(enc.Encode(&doc), enc.Close()); err != nil {
		return "", fmt.Errorf("encoding the document: %w", err)
	}

	return out.String(), nil
}

// moveAnchors gives an alias whose anchor was taken out the anchored value itself, anchor included; the later aliases
// of it then name that one. anchors maps each anchored node met, in the document's order, to where it stands now.
func moveAnchors(n *yaml.Node, anchors map[*yaml.Node]*yaml.Node) {
	anchored := n
	if n.Kind == yaml.AliasNode {
		anchored = n.Alias
	}

	if at := anchors[anchored]; at != nil {
		*n = yaml.Node{Kind: yaml.AliasNode, Value: at.Anchor, Alias: at}

		return
	}

	if n.Kind == yaml.AliasNode {
		*n = *anchored
	}

	if n.Anchor != "" {
		anchors[anchored] = n
	}

	for _, child := range n.Content {
		moveAnchors(child, anchors)
	}
}
