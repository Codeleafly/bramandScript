package vm

import (
	"flag"
	"fmt"
	"sync"
)

type PermissionType string

const (
	PermRun   PermissionType = "run"   // exec
	PermWrite PermissionType = "write" // write_file, append_file, delete_file
	PermNet   PermissionType = "net"   // tcp_listen, web sockets
	PermRead  PermissionType = "read"  // read_file, list_dir
)

type Permissions struct {
	mu         sync.RWMutex
	AllowAll   bool
	AllowRun   bool
	AllowWrite bool
	AllowNet   bool
	AllowRead  bool
}

var (
	permsMu                         sync.RWMutex
	permissionsExplicitlyConfigured bool
	globalPermissions               = &Permissions{
		AllowRead: true, // Read allowed by default unless restricted
	}
)

func (p *Permissions) clone() *Permissions {
	if p == nil {
		return &Permissions{AllowRead: true}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return &Permissions{
		AllowAll:   p.AllowAll,
		AllowRun:   p.AllowRun,
		AllowWrite: p.AllowWrite,
		AllowNet:   p.AllowNet,
		AllowRead:  p.AllowRead,
	}
}

func GetPermissions() *Permissions {
	permsMu.RLock()
	p := globalPermissions
	permsMu.RUnlock()
	return p
}

func SetPermissions(p *Permissions) {
	if p != nil {
		permsMu.Lock()
		globalPermissions = p
		permissionsExplicitlyConfigured = true
		permsMu.Unlock()
	}
}

func ResetPermissions() {
	permsMu.Lock()
	globalPermissions = &Permissions{
		AllowRead: true,
	}
	permissionsExplicitlyConfigured = false
	permsMu.Unlock()
}

func ClonePermissions() *Permissions {
	permsMu.RLock()
	p := globalPermissions
	permsMu.RUnlock()
	return p.clone()
}

func isPermissionsExplicitlyConfigured() bool {
	permsMu.RLock()
	explicit := permissionsExplicitlyConfigured
	permsMu.RUnlock()
	return explicit
}

func isTestMode() bool {
	if IsTestRunnerActive() {
		return true
	}
	return flag.Lookup("test.v") != nil
}

func checkPermsStruct(p *Permissions, perm PermissionType, explicit bool) error {
	// Test mode only grants default permissions when permissions have NOT been explicitly configured.
	if !explicit && isTestMode() {
		return nil
	}

	if p == nil {
		p = &Permissions{AllowRead: true}
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	if p.AllowAll {
		return nil
	}

	switch perm {
	case PermRun:
		if !p.AllowRun {
			return fmt.Errorf("PermissionDenied: execution of external processes requires '--allow-run' or '--allow-all'")
		}
	case PermWrite:
		if !p.AllowWrite {
			return fmt.Errorf("PermissionDenied: file system write access requires '--allow-write' or '--allow-all'")
		}
	case PermNet:
		if !p.AllowNet {
			return fmt.Errorf("PermissionDenied: network listen access requires '--allow-net' or '--allow-all'")
		}
	case PermRead:
		if !p.AllowRead {
			return fmt.Errorf("PermissionDenied: file system read access requires '--allow-read' or '--allow-all'")
		}
	}
	return nil
}

func (vm *VM) CheckPermission(perm PermissionType) error {
	if vm != nil {
		// First check package supply-chain contracts on this VM (enforced strictly in all modes).
		if err := vm.checkPackageContracts(perm); err != nil {
			return err
		}
		if vm.perms != nil {
			return checkPermsStruct(vm.perms, perm, vm.permsExplicit)
		}
	}

	if active := GetActiveVM(); active != nil && active != vm {
		if err := active.checkPackageContracts(perm); err != nil {
			return err
		}
	}

	permsMu.RLock()
	explicit := permissionsExplicitlyConfigured
	p := globalPermissions
	permsMu.RUnlock()

	return checkPermsStruct(p, perm, explicit)
}

func CheckPermission(perm PermissionType) error {
	if active := GetActiveVM(); active != nil {
		return active.CheckPermission(perm)
	}

	permsMu.RLock()
	explicit := permissionsExplicitlyConfigured
	p := globalPermissions
	permsMu.RUnlock()

	return checkPermsStruct(p, perm, explicit)
}
