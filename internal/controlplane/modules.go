package controlplane

import "github.com/kl3inIT/hypomnema/internal/controlplane/module"

// Modules are the features compiled in, in the order they open: the one place the core names them (Sailry
// internal/assembly/host/harness.go:20-37).
func Modules() []module.Module {
	return []module.Module{}
}
