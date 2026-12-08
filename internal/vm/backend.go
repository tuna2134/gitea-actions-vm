package vm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"libvirt.org/go/libvirt"
)

// State is a small, JSON friendly view of a libvirt domain state.
type State string

const (
	StateRunning State = "running"
	StateShutoff State = "shutoff"
	StatePaused  State = "paused"
	StateCrashed State = "crashed"
	StateBlocked State = "blocked"
	StateUnknown State = "unknown"
	StateAbsent  State = "absent"
)

// DomainInfo is the information the reconciler needs about a domain.
type DomainInfo struct {
	Name  string
	UUID  string
	State State
}

// ErrDomainNotFound is returned by State when the domain does not exist.
var ErrDomainNotFound = errors.New("domain not found")

// Backend wraps one libvirt connection.
type Backend struct {
	conn *libvirt.Connect
}

// Connect opens the libvirt connection and enables keep-alive so a long
// running controller notices a daemon restart instead of hanging forever.
func Connect(uri string) (*Backend, error) {
	if strings.TrimSpace(uri) == "" {
		return nil, fmt.Errorf("vm: empty libvirt URI")
	}
	conn, err := libvirt.NewConnect(uri)
	if err != nil {
		return nil, fmt.Errorf("vm: connecting to %s: %w", uri, err)
	}
	// The keep-alive interval is in seconds.  Failing to enable it is not
	// fatal (some daemons disable it).
	_ = conn.SetKeepAlive(30, 3)
	return &Backend{conn: conn}, nil
}

// Conn exposes the raw libvirt connection for the storage manager.
func (b *Backend) Conn() *libvirt.Connect { return b.conn }

// Close closes the libvirt connection.
func (b *Backend) Close() {
	if b.conn != nil {
		_, _ = b.conn.Close()
		b.conn = nil
	}
}

// DefineStart defines the domain and starts it.  A failed start undefines the
// freshly defined domain so no half-created domain is left behind.
func (b *Backend) DefineStart(xmlDoc string) (DomainInfo, error) {
	dom, err := b.conn.DomainDefineXML(xmlDoc)
	if err != nil {
		return DomainInfo{}, fmt.Errorf("defining domain: %w", err)
	}
	defer dom.Free()

	name, _ := dom.GetName()
	uuid, _ := dom.GetUUIDString()
	if err := dom.Create(); err != nil {
		_ = dom.Undefine()
		return DomainInfo{}, fmt.Errorf("starting domain %s: %w", name, err)
	}
	return DomainInfo{Name: name, UUID: uuid, State: StateRunning}, nil
}

// State returns the current state of a domain.
func (b *Backend) State(name string) (State, error) {
	dom, err := b.conn.LookupDomainByName(name)
	if err != nil {
		if IsDomainNotFound(err) {
			return StateAbsent, ErrDomainNotFound
		}
		return StateUnknown, fmt.Errorf("looking up domain %s: %w", name, err)
	}
	defer dom.Free()

	state, _, err := dom.GetState()
	if err != nil {
		return StateUnknown, fmt.Errorf("querying state of %s: %w", name, err)
	}
	switch state {
	case libvirt.DOMAIN_RUNNING:
		return StateRunning, nil
	case libvirt.DOMAIN_SHUTOFF:
		return StateShutoff, nil
	case libvirt.DOMAIN_PAUSED:
		return StatePaused, nil
	case libvirt.DOMAIN_CRASHED:
		return StateCrashed, nil
	case libvirt.DOMAIN_BLOCKED:
		return StateBlocked, nil
	}
	return StateUnknown, nil
}

// DestroyAndUndefine stops the domain (ACPI shutdown first, then a forced
// destroy after grace) and removes its definition.  A missing domain is not
// an error.
func (b *Backend) DestroyAndUndefine(ctx context.Context, name string, grace time.Duration) error {
	dom, err := b.conn.LookupDomainByName(name)
	if err != nil {
		if IsDomainNotFound(err) {
			return nil
		}
		return fmt.Errorf("looking up domain %s: %w", name, err)
	}
	defer dom.Free()

	if state, _, err := dom.GetState(); err == nil && isActive(state) {
		// ACPI shutdown lets cloud-init finish flushing logs and the
		// runner exit cleanly; fall back to a hard destroy.
		if err := dom.Shutdown(); err != nil {
			_ = dom.Destroy()
		} else if !waitForShutdown(ctx, dom, grace) {
			_ = dom.Destroy()
		}
	}

	if err := dom.UndefineFlags(libvirt.DOMAIN_UNDEFINE_NVRAM | libvirt.DOMAIN_UNDEFINE_MANAGED_SAVE | libvirt.DOMAIN_UNDEFINE_SNAPSHOTS_METADATA); err != nil {
		// Some of those flags are rejected when the corresponding state
		// does not exist; fall back to a plain undefine.
		if err := dom.Undefine(); err != nil && !IsDomainNotFound(err) {
			return fmt.Errorf("undefining domain %s: %w", name, err)
		}
	}
	return nil
}

func waitForShutdown(ctx context.Context, dom *libvirt.Domain, grace time.Duration) bool {
	deadline := time.Now().Add(grace)
	for {
		if state, _, err := dom.GetState(); err == nil && !isActive(state) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
		}
	}
}

func isActive(state libvirt.DomainState) bool {
	switch state {
	case libvirt.DOMAIN_RUNNING, libvirt.DOMAIN_PAUSED, libvirt.DOMAIN_BLOCKED, libvirt.DOMAIN_CRASHED, libvirt.DOMAIN_PMSUSPENDED:
		return true
	}
	return false
}

// List returns every defined domain whose name starts with prefix.
func (b *Backend) List(prefix string) ([]DomainInfo, error) {
	domains, err := b.conn.ListAllDomains(libvirt.CONNECT_LIST_DOMAINS_ACTIVE | libvirt.CONNECT_LIST_DOMAINS_INACTIVE)
	if err != nil {
		return nil, fmt.Errorf("listing domains: %w", err)
	}
	out := make([]DomainInfo, 0, len(domains))
	for i := range domains {
		dom := &domains[i]
		name, err := dom.GetName()
		if err != nil {
			dom.Free()
			continue
		}
		if prefix != "" && !strings.HasPrefix(name, prefix) {
			dom.Free()
			continue
		}
		uuid, _ := dom.GetUUIDString()
		state := StateUnknown
		if raw, _, err := dom.GetState(); err == nil {
			switch raw {
			case libvirt.DOMAIN_RUNNING:
				state = StateRunning
			case libvirt.DOMAIN_SHUTOFF:
				state = StateShutoff
			case libvirt.DOMAIN_PAUSED:
				state = StatePaused
			case libvirt.DOMAIN_CRASHED:
				state = StateCrashed
			case libvirt.DOMAIN_BLOCKED:
				state = StateBlocked
			}
		}
		dom.Free()
		out = append(out, DomainInfo{Name: name, UUID: uuid, State: state})
	}
	return out, nil
}

// DomainXML returns the XML of a defined domain, used by `gitea-actions-vm
// list --xml` and by diagnostics.
func (b *Backend) DomainXML(name string) (string, error) {
	dom, err := b.conn.LookupDomainByName(name)
	if err != nil {
		return "", err
	}
	defer dom.Free()
	return dom.GetXMLDesc(0)
}

// IsDomainNotFound reports whether err is libvirt's "no such domain" error.
func IsDomainNotFound(err error) bool {
	if err == nil {
		return false
	}
	var libvirtErr libvirt.Error
	if errors.As(err, &libvirtErr) {
		return libvirtErr.Code == libvirt.ERR_NO_DOMAIN
	}
	return false
}

// NetworkExists reports whether a libvirt network with that name is defined.
func (b *Backend) NetworkExists(name string) (bool, error) {
	network, err := b.conn.LookupNetworkByName(name)
	if err != nil {
		var libvirtErr libvirt.Error
		if errors.As(err, &libvirtErr) && libvirtErr.Code == libvirt.ERR_NO_NETWORK {
			return false, nil
		}
		return false, err
	}
	_ = network.Free()
	return true, nil
}
