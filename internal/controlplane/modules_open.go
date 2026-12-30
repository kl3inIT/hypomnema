package controlplane

import (
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/module"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/skillpack"
)

// The tool families are the process's, which `hypomnema bots prompt` reads too.
func init() {
	var families []agenttool.ToolFamily
	for _, m := range Modules() {
		families = append(families, m.Family)
	}

	agenttool.UseModules(families...)
}

type openedModule struct {
	id string
	module.Parts
}

func checkModules(mods []module.Module) error {
	seen := map[string]bool{}
	for _, m := range mods {
		if seen[m.ID] {
			return fmt.Errorf("two modules are named %q", m.ID)
		}

		seen[m.ID] = true
	}

	return nil
}

func moduleSkills(mods []module.Module) (out []skillpack.Skill, err error) {
	for _, m := range mods {
		sk, skillErr := skillpack.FromFS(m.Skill, func(p string) bool { return strings.HasPrefix(p, "scripts/") })
		out, err = append(out, sk), errors.Join(err, skillErr)
	}

	return out, err
}
