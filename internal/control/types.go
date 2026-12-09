// Package control defines the controller-owned state snapshot exchanged over
// gRPC between the controller and the management API.
package control

import (
	"time"

	"gitea-actions-vm/internal/catalog"
)

// Overview is the JSON document returned by GET /api/v1/overview.
type Overview struct {
	Version           string            `json:"version"`
	UptimeSeconds     int64             `json:"uptimeSeconds"`
	PoolSize          int               `json:"poolSize"`
	Instances         int               `json:"instances"`
	Queued            int               `json:"queued"`
	Queue             []QueueEntry      `json:"queue"`
	Mode              string            `json:"mode"`
	MaxVMs            int               `json:"maxVms"`
	DHCP              bool              `json:"dhcp"`
	WebhookConfigured bool              `json:"webhookConfigured"`
	Images            []catalog.Image   `json:"images"`
	Profiles          []catalog.Profile `json:"profiles"`
	CatalogFile       string            `json:"catalogFile"`
	Network           NetworkInfo       `json:"network"`
	IP                IPInfo            `json:"ip"`
	OS                OSInfo            `json:"os"`
	Gitea             GiteaInfo         `json:"gitea"`
	Storage           StorageInfo       `json:"storage"`
	Controller        ControllerInfo    `json:"controller"`
}

type NetworkInfo struct {
	Mode    string `json:"mode"`
	Bridge  string `json:"bridge"`
	Network string `json:"network"`
}

type IPInfo struct {
	CIDR      string   `json:"cidr"`
	Range     string   `json:"range"`
	Gateway   string   `json:"gateway"`
	DNS       []string `json:"dns"`
	MACPrefix string   `json:"macPrefix"`
	Usable    int      `json:"usable"`
}

type OSInfo struct {
	ID        string `json:"id"`
	Arch      string `json:"arch"`
	BaseImage string `json:"baseImage"`
	MemoryMB  uint64 `json:"memoryMb"`
	VCPUs     int    `json:"vcpus"`
	DiskGB    uint64 `json:"diskGb"`
}

type GiteaInfo struct {
	Configured        bool     `json:"configured"`
	URL               string   `json:"url"`
	Labels            []string `json:"labels"`
	RunnerVersion     string   `json:"runnerVersion"`
	Ephemeral         bool     `json:"ephemeral"`
	Sudo              bool     `json:"sudo"`
	JobScript         bool     `json:"jobScript"`
	WebhookConfigured bool     `json:"webhookConfigured"`
	WebhookURL        string   `json:"webhookUrl"`
}

type StorageInfo struct {
	Pool string `json:"pool"`
	Dir  string `json:"dir"`
}

type ControllerInfo struct {
	ReconcileInterval string `json:"reconcileInterval"`
	MaxLifetime       string `json:"maxLifetime"`
	ShutdownGrace     string `json:"shutdownGrace"`
}

// Instance is one VM as returned by GET /api/v1/instances.
type Instance struct {
	Name        string    `json:"name"`
	State       string    `json:"state"`
	IP          string    `json:"ip"`
	MAC         string    `json:"mac"`
	PrefixLen   int       `json:"prefixLen"`
	Gateway     string    `json:"gateway"`
	OSID        string    `json:"osId"`
	JobID       int64     `json:"jobId,omitempty"`
	RunID       int64     `json:"runId,omitempty"`
	Repo        string    `json:"repo,omitempty"`
	ImageID     string    `json:"imageId"`
	Profile     string    `json:"profile"`
	Bridge      string    `json:"bridge,omitempty"`
	Network     string    `json:"network,omitempty"`
	DHCP        bool      `json:"dhcp,omitempty"`
	Labels      []string  `json:"labels"`
	VCPUs       int       `json:"vcpus"`
	MemoryMB    uint64    `json:"memoryMb"`
	DiskGB      uint64    `json:"diskGb"`
	StoragePool string    `json:"storagePool"`
	RootVolume  string    `json:"rootVolume"`
	SeedVolume  string    `json:"seedVolume"`
	CreatedAt   time.Time `json:"createdAt"`
	AgeSeconds  int64     `json:"ageSeconds"`
	Runner      bool      `json:"runner"`
}

type QueueEntry struct {
	Position       int      `json:"position"`
	JobID          int64    `json:"jobId"`
	RunID          int64    `json:"runId,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	Labels         []string `json:"labels"`
	WaitingSeconds int64    `json:"waitingSeconds"`
}

type Settings struct {
	Mode   string `json:"mode"`
	MaxVMs int    `json:"maxVms"`
}

// GiteaSettings is the masked Gitea view returned by the API.
type GiteaSettings struct {
	URL               string `json:"url"`
	Configured        bool   `json:"configured"`
	WebhookConfigured bool   `json:"webhookConfigured"`
	WebhookURL        string `json:"webhookUrl"`
}

// GiteaUpdate uses nil pointers for "leave unchanged".
type GiteaUpdate struct {
	URL               *string `json:"url,omitempty"`
	RegistrationToken *string `json:"registrationToken,omitempty"`
	WebhookSecret     *string `json:"webhookSecret,omitempty"`
	WebhookURL        *string `json:"webhookUrl,omitempty"`
}

// Snapshot is the complete controller state exchanged over gRPC.
type Snapshot struct {
	Overview  Overview          `json:"overview"`
	Instances []Instance        `json:"instances"`
	Queue     []QueueEntry      `json:"queue"`
	Images    []catalog.Image   `json:"images"`
	Profiles  []catalog.Profile `json:"profiles"`
	Settings  Settings          `json:"settings"`
	Gitea     GiteaSettings     `json:"gitea"`
}
