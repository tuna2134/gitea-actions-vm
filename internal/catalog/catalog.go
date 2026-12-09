// Package catalog stores the images and per-label runner profiles managed by
// the UI.
//
// The catalog is a small JSON file (GAV_CATALOG_FILE, by default
// <state>/catalog.json).  An image is a cloud image on the host; a profile
// binds a set of Gitea runner labels to one image and a VM size (vCPUs,
// memory, disk, pool size).  The controller reconciles one pool per profile.
package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"gitea-actions-vm/internal/boltstore"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/ipam"
)

// Version is the catalog schema version.
const Version = 1

// Scheduling modes.
const (
	// ModeOnDemand creates a VM only when a workflow_job webhook reports a
	// queued job; no VMs are kept warm.
	ModeOnDemand = "on-demand"
	// ModePool keeps each profile's PoolSize of VMs warm.
	ModePool = "pool"
)

// ErrNotFound is returned when an image or profile does not exist.
var ErrNotFound = errors.New("not found")

var (
	imageIDPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	profilePattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	labelNamePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	packageNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+.:_@/=-]*$`)
	// Linux interface names are limited to 15 characters.
	bridgePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$`)
)

// Image is a cloud image available to profiles.
type Image struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Path is the local qcow2 path.  It may be empty when URL is set; the
	// controller downloads the image into its cache and fills Path in.
	Path string `json:"path"`
	URL  string `json:"url,omitempty"`
	OSID string `json:"osId"`
	Arch string `json:"arch"`
	// Packages are installed by cloud-init before the runner starts.  They
	// are image-specific because package names differ between distributions
	// (for example nodejs vs node, or git vs git-core).  A nil list falls
	// back to GAV_CLOUD_INIT_PACKAGES.
	Packages []string `json:"packages,omitempty"`
	// Installers are official third-party installers run during cloud-init.
	// Currently "docker" installs Docker CE from download.docker.com.
	Installers []string `json:"installers,omitempty"`
	// PreInstallScript runs as root before cloud-init installs Packages.
	// It is useful for configuring apt mirrors or adding repositories.
	PreInstallScript string `json:"preInstallScript,omitempty"`
	// SetupScript is an optional root shell snippet run after packages and
	// before the runner starts.  It is image-specific and unrestricted.
	SetupScript string `json:"setupScript,omitempty"`
}

// Profile is a runner class: Gitea labels plus the image and VM size used for
// the VMs that register with those labels.
type Profile struct {
	Name    string   `json:"name"`
	Labels  []string `json:"labels"`
	ImageID string   `json:"imageId"`
	// Bridge overrides GAV_BRIDGE for VMs of this profile.  Empty means the
	// global bridge (or libvirt network) is used.
	Bridge string `json:"bridge,omitempty"`
	// DHCP asks cloud-init to use DHCP instead of the static IP settings.
	// When IPCIDR/IPRange/IPGateway are all empty and DHCP is false, the
	// profile inherits the global GAV_DHCP / static configuration.
	DHCP      bool     `json:"dhcp,omitempty"`
	IPCIDR    string   `json:"ipCidr,omitempty"`
	IPRange   string   `json:"ipRange,omitempty"`
	IPGateway string   `json:"ipGateway,omitempty"`
	IPDNS     []string `json:"ipDns,omitempty"`
	VCPUs     int      `json:"vcpus"`
	MemoryMB  uint64   `json:"memoryMb"`
	DiskGB    uint64   `json:"diskGb"`
	PoolSize  int      `json:"poolSize"`
}

// Gitea holds the controller-wide Gitea connection settings.  Secrets are
// stored in the catalog file (mode 0600) and never returned by the API.
type Gitea struct {
	URL               string `json:"url,omitempty"`
	RegistrationToken string `json:"registrationToken,omitempty"`
	WebhookSecret     string `json:"webhookSecret,omitempty"`
	// WebhookURL is the public URL Gitea should call.  When empty the
	// controller derives it from GAV_WEBHOOK_ADDR / GAV_WEBHOOK_URL.
	WebhookURL string `json:"webhookUrl,omitempty"`
}

// Catalog is the on-disk document.
type Catalog struct {
	Version  int       `json:"version"`
	Mode     string    `json:"mode,omitempty"`
	MaxVMs   int       `json:"maxVms,omitempty"`
	Gitea    Gitea     `json:"gitea,omitempty"`
	Images   []Image   `json:"images"`
	Profiles []Profile `json:"profiles"`
}

// DefaultFromConfig builds the catalog used on first start (or when
// GAV_CATALOG_FILE does not exist) from the legacy environment variables.
func DefaultFromConfig(cfg *config.Config) Catalog {
	cat := Catalog{
		Version: Version,
		Mode:    cfg.PoolMode,
		MaxVMs:  cfg.MaxVMs,
		Gitea: Gitea{
			URL:               cfg.GiteaURL,
			RegistrationToken: cfg.RegistrationToken,
			WebhookSecret:     cfg.GiteaWebhookSecret,
			WebhookURL:        cfg.WebhookPublicURL,
		},
	}
	// The UI can create the first image/profile.  GAV_BASE_IMAGE only seeds a
	// default catalog for CLI-only installations.
	if strings.TrimSpace(cfg.BaseImage) == "" {
		return cat
	}
	labels, _ := NormalizeLabels(cfg.RunnerLabels)
	cat.Images = []Image{{
		ID:   "default",
		Name: cfg.OSID,
		Path: cfg.BaseImage,
		OSID: cfg.OSID,
		Arch: cfg.ArchForOSInfo(),
	}}
	cat.Profiles = []Profile{{
		Name:     "default",
		Labels:   labels,
		DHCP:     cfg.DHCP,
		ImageID:  "default",
		VCPUs:    cfg.VCPUs,
		MemoryMB: cfg.MemoryMB,
		DiskGB:   cfg.DiskGB,
		PoolSize: cfg.PoolSize,
	}}
	return cat
}

// NormalizeLabels trims, deduplicates and expands runner labels.
//
// Only host-mode labels are supported: "ubuntu-24.04" becomes
// "ubuntu-24.04:host".  Labels that already end in ":host" are kept; other
// suffixes such as ":docker://image" are rejected.
func NormalizeLabels(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := map[string]struct{}{}
	for _, value := range raw {
		for _, part := range strings.Split(value, ",") {
			label := strings.TrimSpace(part)
			if label == "" {
				continue
			}
			if strings.Contains(label, ":") {
				if !strings.HasSuffix(label, ":host") {
					return nil, fmt.Errorf("unsupported label %q: only host-mode labels (label:host) are supported", label)
				}
			} else {
				label += ":host"
			}
			name := strings.TrimSuffix(label, ":host")
			if !labelNamePattern.MatchString(name) {
				return nil, fmt.Errorf("invalid label %q", label)
			}
			if _, exists := seen[label]; exists {
				continue
			}
			seen[label] = struct{}{}
			out = append(out, label)
		}
	}
	return out, nil
}

// NormalizePackages trims and deduplicates a package list.  A nil input stays
// nil (use the global default); an explicitly empty list is treated as nil as
// well, so the UI can simply leave the field blank.
func NormalizePackages(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	seen := map[string]struct{}{}
	for _, value := range raw {
		for _, part := range strings.Split(value, ",") {
			name := strings.TrimSpace(part)
			if name == "" {
				continue
			}
			// Common distro spelling: Debian/Ubuntu package is nodejs.
			if name == "node.js" || name == "node-js" {
				name = "nodejs"
			}
			if !packageNamePattern.MatchString(name) {
				return nil, fmt.Errorf("invalid package name %q", name)
			}
			if _, exists := seen[name]; exists {
				continue
			}
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// Validate normalizes labels and checks the catalog structure.
func (c *Catalog) Validate() error {
	if c.Version != 0 && c.Version != Version {
		return fmt.Errorf("unsupported catalog version %d", c.Version)
	}
	c.Version = Version
	c.Mode = strings.TrimSpace(c.Mode)
	if c.Mode == "" {
		c.Mode = ModeOnDemand
	}
	if c.Mode != ModeOnDemand && c.Mode != ModePool {
		return fmt.Errorf("invalid mode %q (want %s or %s)", c.Mode, ModeOnDemand, ModePool)
	}
	if c.MaxVMs < 0 {
		return fmt.Errorf("maxVms must not be negative")
	}
	c.Gitea.URL = strings.TrimRight(strings.TrimSpace(c.Gitea.URL), "/")
	c.Gitea.RegistrationToken = strings.TrimSpace(c.Gitea.RegistrationToken)
	c.Gitea.WebhookSecret = strings.TrimSpace(c.Gitea.WebhookSecret)
	c.Gitea.WebhookURL = strings.TrimRight(strings.TrimSpace(c.Gitea.WebhookURL), "/")
	if c.Gitea.WebhookURL != "" {
		parsed, err := url.Parse(c.Gitea.WebhookURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("gitea webhookUrl %q must be an absolute http(s) URL", c.Gitea.WebhookURL)
		}
	}
	if c.Gitea.URL != "" {
		parsed, err := url.Parse(c.Gitea.URL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("gitea url %q must be an absolute http(s) URL", c.Gitea.URL)
		}
	}

	seenImages := map[string]struct{}{}
	for i := range c.Images {
		image := &c.Images[i]
		image.ID = strings.TrimSpace(image.ID)
		image.Name = strings.TrimSpace(image.Name)
		image.Path = strings.TrimSpace(image.Path)
		image.URL = strings.TrimSpace(image.URL)
		image.OSID = strings.TrimSpace(image.OSID)
		image.Arch = strings.TrimSpace(image.Arch)
		if image.Arch == "" {
			image.Arch = "x86_64"
		}
		if image.Name == "" {
			image.Name = image.ID
		}
		if image.ID == "" || !imageIDPattern.MatchString(image.ID) {
			return fmt.Errorf("image %d: invalid id %q", i, image.ID)
		}
		if _, exists := seenImages[image.ID]; exists {
			return fmt.Errorf("duplicate image id %q", image.ID)
		}
		seenImages[image.ID] = struct{}{}
		if image.URL != "" {
			parsed, err := url.Parse(image.URL)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return fmt.Errorf("image %q: url must be an absolute http(s) URL", image.ID)
			}
		}
		if image.Path == "" && image.URL == "" {
			return fmt.Errorf("image %q: path or url is required", image.ID)
		}
		if image.Path != "" && !filepath.IsAbs(image.Path) {
			return fmt.Errorf("image %q: path must be an absolute path", image.ID)
		}
		if image.OSID == "" {
			return fmt.Errorf("image %q: osId is required", image.ID)
		}
		packages, err := NormalizePackages(image.Packages)
		if err != nil {
			return fmt.Errorf("image %q: %w", image.ID, err)
		}
		image.Packages = packages
		installers, err := NormalizeInstallers(image.Installers)
		if err != nil {
			return fmt.Errorf("image %q: %w", image.ID, err)
		}
		image.Installers = installers
		image.PreInstallScript = strings.TrimSpace(image.PreInstallScript)
		if len(image.PreInstallScript) > 64<<10 {
			return fmt.Errorf("image %q: preInstallScript is too large", image.ID)
		}
		image.SetupScript = strings.TrimSpace(image.SetupScript)
		if len(image.SetupScript) > 64<<10 {
			return fmt.Errorf("image %q: setupScript is too large", image.ID)
		}
	}

	seenProfiles := map[string]struct{}{}
	for i := range c.Profiles {
		profile := &c.Profiles[i]
		profile.Name = strings.TrimSpace(profile.Name)
		if profile.Name == "" || !profilePattern.MatchString(profile.Name) {
			return fmt.Errorf("profile %d: invalid name %q", i, profile.Name)
		}
		if _, exists := seenProfiles[profile.Name]; exists {
			return fmt.Errorf("duplicate profile name %q", profile.Name)
		}
		seenProfiles[profile.Name] = struct{}{}
		if _, exists := seenImages[profile.ImageID]; !exists {
			return fmt.Errorf("profile %q references unknown image %q", profile.Name, profile.ImageID)
		}
		if profile.PoolSize < 0 || profile.VCPUs < 0 || profile.MemoryMB < 0 || profile.DiskGB < 0 {
			return fmt.Errorf("profile %q: resources must not be negative", profile.Name)
		}
		profile.Bridge = strings.TrimSpace(profile.Bridge)
		if profile.Bridge != "" && !bridgePattern.MatchString(profile.Bridge) {
			return fmt.Errorf("profile %q: invalid bridge %q", profile.Name, profile.Bridge)
		}
		profile.IPCIDR = strings.TrimSpace(profile.IPCIDR)
		profile.IPRange = strings.ReplaceAll(strings.TrimSpace(profile.IPRange), " ", "")
		profile.IPGateway = strings.TrimSpace(profile.IPGateway)
		profile.IPDNS = compactStrings(profile.IPDNS)
		for _, server := range profile.IPDNS {
			if _, err := netip.ParseAddr(server); err != nil {
				return fmt.Errorf("profile %q: invalid DNS server %q", profile.Name, server)
			}
		}
		hasIP := profile.IPCIDR != "" || profile.IPRange != "" || profile.IPGateway != ""
		allIP := profile.IPCIDR != "" && profile.IPRange != "" && profile.IPGateway != ""
		if hasIP && !allIP {
			return fmt.Errorf("profile %q: ipCidr, ipRange and ipGateway must be set together", profile.Name)
		}
		if profile.DHCP && hasIP {
			return fmt.Errorf("profile %q: DHCP cannot be combined with static IP settings", profile.Name)
		}
		if allIP {
			if _, err := ipam.NewAllocator(profile.IPRange, profile.IPCIDR, profile.IPGateway, "52:54:00", nil); err != nil {
				return fmt.Errorf("profile %q: %w", profile.Name, err)
			}
		}
		labels, err := NormalizeLabels(profile.Labels)
		if err != nil {
			return fmt.Errorf("profile %q: %w", profile.Name, err)
		}
		profile.Labels = labels
	}
	return nil
}

// Image returns an image by ID.
func (c Catalog) Image(id string) (Image, bool) {
	for _, image := range c.Images {
		if image.ID == id {
			return image, true
		}
	}
	return Image{}, false
}

// Profile returns a profile by name.
func (c Catalog) Profile(name string) (Profile, bool) {
	for _, profile := range c.Profiles {
		if profile.Name == name {
			return profile, true
		}
	}
	return Profile{}, false
}

// Store owns the catalog file.
type Store struct {
	path string
	bolt *boltstore.Store
	mu   sync.Mutex
	cat  Catalog
}

// OpenBolt loads the catalog from the controller's bbolt database.  If the
// bucket is empty, the legacy JSON file is imported (when present), otherwise
// fallback is used.  A nil fallback with no legacy file is an error.
func OpenBolt(store *boltstore.Store, legacyPath string, fallback *Catalog) (*Store, error) {
	if store == nil {
		return nil, errors.New("catalog: nil bolt store")
	}
	data, err := store.LoadCatalog()
	if err != nil {
		return nil, fmt.Errorf("catalog: loading from controller database: %w", err)
	}
	cat := Catalog{}
	switch {
	case data != nil:
		if err := json.Unmarshal(data, &cat); err != nil {
			return nil, fmt.Errorf("catalog: parsing controller database: %w", err)
		}
	case legacyPath != "":
		if legacy, err := os.ReadFile(legacyPath); err == nil {
			if err := json.Unmarshal(legacy, &cat); err != nil {
				return nil, fmt.Errorf("catalog: parsing legacy %s: %w", legacyPath, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("catalog: reading legacy %s: %w", legacyPath, err)
		} else if fallback == nil {
			return nil, errors.New("catalog: no catalog in controller database")
		} else {
			cat = clone(*fallback)
		}
	case fallback == nil:
		return nil, errors.New("catalog: no catalog in controller database")
	default:
		cat = clone(*fallback)
	}
	if err := cat.Validate(); err != nil {
		return nil, err
	}
	out := &Store{path: legacyPath, bolt: store, cat: cat}
	if data == nil {
		if err := out.saveLocked(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Open loads the catalog at path, creating it from fallback when the file does
// not exist yet.  A nil fallback means "the file must already exist".
func Open(path string, fallback *Catalog) (*Store, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("catalog: empty path")
	}

	store := &Store{path: path}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &store.cat); err != nil {
			return nil, fmt.Errorf("catalog: parsing %s: %w", path, err)
		}
	case errors.Is(err, os.ErrNotExist):
		if fallback == nil {
			return nil, fmt.Errorf("catalog: %s does not exist", path)
		}
		store.cat = clone(*fallback)
	default:
		return nil, fmt.Errorf("catalog: reading %s: %w", path, err)
	}
	if err := store.cat.Validate(); err != nil {
		return nil, fmt.Errorf("catalog %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("catalog: creating directory: %w", err)
	}
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		store.mu.Lock()
		err := store.saveLocked()
		store.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	return store, nil
}

// Path returns the catalog file path.
func (s *Store) Path() string { return s.path }

// Snapshot returns a deep copy of the catalog.
func (s *Store) Snapshot() Catalog {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clone(s.cat)
}

// Images returns a copy of the image list.
func (s *Store) Images() []Image { return s.Snapshot().Images }

// Profiles returns a copy of the profile list.
func (s *Store) Profiles() []Profile { return s.Snapshot().Profiles }

// Image returns an image by ID.
func (s *Store) Image(id string) (Image, bool) {
	image, ok := s.Snapshot().Image(id)
	return image, ok
}

// Profile returns a profile by name.
func (s *Store) Profile(name string) (Profile, bool) {
	profile, ok := s.Snapshot().Profile(name)
	return profile, ok
}

// UpsertImage adds or replaces an image.
func (s *Store) UpsertImage(image Image) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.cat)
	replaced := false
	for i := range next.Images {
		if next.Images[i].ID == image.ID {
			next.Images[i] = image
			replaced = true
			break
		}
	}
	if !replaced {
		next.Images = append(next.Images, image)
	}
	if err := next.Validate(); err != nil {
		return err
	}
	if err := s.saveLockedValue(next); err != nil {
		return err
	}
	s.cat = next
	return nil
}

// UpsertProfile adds or replaces a profile.
func (s *Store) UpsertProfile(profile Profile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.cat)
	replaced := false
	for i := range next.Profiles {
		if next.Profiles[i].Name == profile.Name {
			next.Profiles[i] = profile
			replaced = true
			break
		}
	}
	if !replaced {
		next.Profiles = append(next.Profiles, profile)
	}
	if err := next.Validate(); err != nil {
		return err
	}
	if err := s.saveLockedValue(next); err != nil {
		return err
	}
	s.cat = next
	return nil
}

// DeleteImage removes an image.  Images referenced by profiles cannot be
// deleted.
func (s *Store) DeleteImage(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.cat)
	index := -1
	for i := range next.Images {
		if next.Images[i].ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("%w: image %q", ErrNotFound, id)
	}
	var users []string
	for _, profile := range next.Profiles {
		if profile.ImageID == id {
			users = append(users, profile.Name)
		}
	}
	if len(users) > 0 {
		return fmt.Errorf("image %q is used by profile(s): %s", id, strings.Join(users, ", "))
	}
	next.Images = append(next.Images[:index], next.Images[index+1:]...)
	if err := next.Validate(); err != nil {
		return err
	}
	if err := s.saveLockedValue(next); err != nil {
		return err
	}
	s.cat = next
	return nil
}

// UpdateGitea replaces the controller-wide Gitea settings.
func (s *Store) UpdateGitea(gitea Gitea) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.cat)
	next.Gitea = gitea
	if err := next.Validate(); err != nil {
		return err
	}
	if err := s.saveLockedValue(next); err != nil {
		return err
	}
	s.cat = next
	return nil
}

// UpdateSettings replaces the scheduling settings.
func (s *Store) UpdateSettings(mode string, maxVMs int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.cat)
	next.Mode = mode
	next.MaxVMs = maxVMs
	if err := next.Validate(); err != nil {
		return err
	}
	if err := s.saveLockedValue(next); err != nil {
		return err
	}
	s.cat = next
	return nil
}

// DeleteProfile removes a profile.  Existing VMs keep running until they are
// reaped.
func (s *Store) DeleteProfile(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.cat)
	index := -1
	for i := range next.Profiles {
		if next.Profiles[i].Name == name {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("%w: profile %q", ErrNotFound, name)
	}
	next.Profiles = append(next.Profiles[:index], next.Profiles[index+1:]...)
	if err := next.Validate(); err != nil {
		return err
	}
	if err := s.saveLockedValue(next); err != nil {
		return err
	}
	s.cat = next
	return nil
}

func (s *Store) saveLockedValue(next Catalog) error {
	if s.bolt != nil {
		data, err := json.Marshal(next)
		if err != nil {
			return fmt.Errorf("catalog: encoding: %w", err)
		}
		if err := s.bolt.SaveCatalog(data); err != nil {
			return fmt.Errorf("catalog: saving to controller database: %w", err)
		}
		return nil
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return fmt.Errorf("catalog: encoding: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".catalog-*.json")
	if err != nil {
		return fmt.Errorf("catalog: creating temporary file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("catalog: chmod: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("catalog: writing: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("catalog: fsync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("catalog: closing: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("catalog: replacing: %w", err)
	}
	return nil
}

func (s *Store) saveLocked() error { return s.saveLockedValue(s.cat) }

func compactStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := map[string]struct{}{}
	for _, value := range in {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NormalizeInstallers validates the supported official installers.
func NormalizeInstallers(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := map[string]struct{}{}
	for _, value := range raw {
		name := strings.ToLower(strings.TrimSpace(value))
		if name == "" {
			continue
		}
		if name != "docker" {
			return nil, fmt.Errorf("unsupported installer %q (supported: docker)", value)
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func clone(c Catalog) Catalog {
	out := Catalog{Version: c.Version, Mode: c.Mode, MaxVMs: c.MaxVMs, Gitea: c.Gitea}
	out.Images = make([]Image, len(c.Images))
	for i := range c.Images {
		image := c.Images[i]
		image.Packages = cloneStrings(image.Packages)
		image.Installers = cloneStrings(image.Installers)
		out.Images[i] = image
	}
	out.Profiles = make([]Profile, 0, len(c.Profiles))
	for _, profile := range c.Profiles {
		// make+copy keeps an empty label list non-nil, so the JSON API emits
		// [] instead of null (the UI renders labels directly).
		labels := make([]string, len(profile.Labels))
		copy(labels, profile.Labels)
		profile.Labels = labels
		out.Profiles = append(out.Profiles, profile)
	}
	return out
}

// Load reads and validates a catalog without creating or modifying it.  It is
// used by read-only commands such as `gav render`.
func Load(path string) (Catalog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Catalog{}, err
	}
	var cat Catalog
	if err := json.Unmarshal(data, &cat); err != nil {
		return Catalog{}, fmt.Errorf("catalog: parsing %s: %w", path, err)
	}
	if err := cat.Validate(); err != nil {
		return Catalog{}, fmt.Errorf("catalog %s: %w", path, err)
	}
	return cat, nil
}
