// Package cloudinit renders the NoCloud seed (meta-data, user-data and
// network-config) that is attached to every runner VM.
//
// The generated documents are plain YAML (marshalled with gopkg.in/yaml.v3)
// and the seed itself is written as an ISO9660 image with a cidata volume
// label (see package seed).  Nothing here talks to libvirt, which keeps the
// documents easy to unit test and to inspect with `gitea-actions-vm render`.
package cloudinit

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"
)

// InterfaceName is the predictable name cloud-init forces on the guest NIC.
const InterfaceName = "eth0"

// Runner describes the Gitea Actions runner installed inside the guest.
type Runner struct {
	InstanceURL       string
	RegistrationToken string
	Binary            string
	InstallDir        string
	DownloadURL       string
	SHA256            string
	User              string
	HomeDir           string
	WorkDir           string
	Labels            []string
	Timeout           time.Duration
	Ephemeral         bool
	Insecure          bool
	DisableCache      bool
	ExtraArgs         []string
}

// Options is the complete description of one seed.
type Options struct {
	Hostname   string
	InstanceID string
	SSHKeys    []string

	// Network.  Address is formatted as 192.0.2.10/24.
	MAC       string
	DHCP      bool
	Address   string
	Gateway   string
	DNS       []string
	MTU       int
	Interface string

	Runner *Runner

	// RunnerSudo grants the runner user passwordless sudo.  Jobs on a
	// host-mode runner can then change the VM, but can also read the
	// root-only bootstrap script and the seed device; disable it for
	// untrusted repositories.
	RunnerSudo bool

	// Packages are installed by cloud-init before the bootstrap script runs
	// (for example git, which the runner needs to fetch actions).
	Packages      []string
	PackageUpdate bool
	// Installers are official third-party installers (currently docker).
	Installers []string
	// PreInstallScript runs in cloud-init's bootcmd, before packages are
	// installed.  It is intended for apt mirror/repository configuration.
	PreInstallScript string
	// SetupScript is an optional root shell snippet run after packages and
	// before bootstrap.
	SetupScript string

	// JobScript is run inside the guest as the runner user instead of a
	// Gitea runner.  It is used by the integration tests and for one-off
	// debugging.
	JobScript string

	// DebugHold keeps the guest running after the bootstrap script exits,
	// instead of powering off, so the log can be inspected over SSH.
	DebugHold bool
}

// Files returns the three NoCloud files keyed by their seed name.
func (o *Options) Files() (map[string][]byte, error) {
	meta, err := o.MetaData()
	if err != nil {
		return nil, err
	}
	user, err := o.UserData()
	if err != nil {
		return nil, err
	}
	network, err := o.NetworkConfig()
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		"meta-data":      meta,
		"user-data":      user,
		"network-config": network,
	}, nil
}

// MetaData renders the cloud-init instance identity document.
func (o *Options) MetaData() ([]byte, error) {
	doc := metaData{
		InstanceID:    o.InstanceID,
		LocalHostname: o.Hostname,
	}
	if doc.InstanceID == "" {
		doc.InstanceID = o.Hostname
	}
	return yaml.Marshal(doc)
}

// NetworkConfig renders a netplan/cloud-init v2 network document that
// configures the NIC statically.  Static assignment (rather than DHCP) is
// what makes GAV_IP_RANGE authoritative on plain bridges.
func (o *Options) NetworkConfig() ([]byte, error) {
	if strings.TrimSpace(o.MAC) == "" {
		return nil, fmt.Errorf("cloud-init network: MAC address is required")
	}
	iface := o.Interface
	if iface == "" {
		iface = InterfaceName
	}
	ethernet := ethernetConfig{
		Match:   ethernetMatch{MACAddress: strings.ToLower(o.MAC)},
		SetName: iface,
		DHCP4:   o.DHCP,
	}
	if o.DHCP {
		// DHCP supplies the address, default route and (unless overridden)
		// the resolvers.
		if len(o.DNS) > 0 {
			ethernet.Nameservers = &nameservers{Addresses: o.DNS}
		}
	} else {
		if strings.TrimSpace(o.Address) == "" {
			return nil, fmt.Errorf("cloud-init network: static address is required when DHCP is disabled")
		}
		if o.MTU > 0 {
			ethernet.MTU = o.MTU
		}
		ethernet.Addresses = []string{o.Address}
		if o.Gateway != "" {
			ethernet.Routes = []route{{To: "default", Via: o.Gateway}}
		}
		if len(o.DNS) > 0 {
			ethernet.Nameservers = &nameservers{Addresses: o.DNS}
		}
	}
	if o.MTU > 0 && o.DHCP {
		ethernet.MTU = o.MTU
	}

	doc := networkConfig{
		Version:   2,
		Ethernets: map[string]ethernetConfig{iface: ethernet},
	}
	return yaml.Marshal(doc)
}

// UserData renders the cloud-config document.  When no runner and no job
// script are configured the document only creates the user and network; the
// VM then stays up for manual work.
func (o *Options) UserData() ([]byte, error) {
	runnerName := "runner"
	runnerHome := "/var/lib/gitea-runner"
	if o.Runner != nil {
		if o.Runner.User != "" {
			runnerName = o.Runner.User
		}
		if o.Runner.HomeDir != "" {
			runnerHome = o.Runner.HomeDir
		}
	}
	if runnerName == "root" && (o.Runner == nil || o.Runner.HomeDir == "") {
		runnerHome = "/root"
	}

	cc := cloudConfig{
		Hostname:          o.Hostname,
		PreserveHostname:  false,
		ManageEtcHosts:    true,
		PackageUpdate:     o.PackageUpdate,
		Packages:          o.Packages,
		SSHAuthorizedKeys: o.SSHKeys,
	}
	if strings.TrimSpace(o.PreInstallScript) != "" {
		cc.BootCmd = append(cc.BootCmd, o.PreInstallScript)
	}
	// root already exists in the cloud image.  Creating it through cloud-init
	// would change /root and root's SSH policy, so only create a non-root
	// runner account.
	if runnerName != "root" {
		runnerUser := cloudUser{
			Name:              runnerName,
			Home:              runnerHome,
			Gecos:             "Gitea Actions runner",
			Shell:             "/bin/bash",
			LockPasswd:        true,
			SSHAuthorizedKeys: o.SSHKeys,
		}
		if o.RunnerSudo {
			runnerUser.Groups = []string{"sudo"}
			runnerUser.Sudo = "ALL=(ALL) NOPASSWD:ALL"
		}
		cc.Users = []cloudUser{runnerUser}
	}

	if o.Runner != nil && o.JobScript == "" {
		config, err := o.Runner.ConfigYAML()
		if err != nil {
			return nil, err
		}
		cc.WriteFiles = append(cc.WriteFiles, writeFile{
			Path:        "/etc/gitea-runner/config.yaml",
			Permissions: "0644",
			Content:     string(config),
		})
	}

	if hasInstaller(o.Installers, "docker") {
		cc.Packages = appendPackage(cc.Packages, "curl")
		cc.RunCmd = append(cc.RunCmd, dockerInstallScript(runnerName))
	}
	if strings.TrimSpace(o.SetupScript) != "" {
		cc.RunCmd = append(cc.RunCmd, o.SetupScript)
	}

	if o.Runner != nil || o.JobScript != "" {
		if o.JobScript != "" {
			cc.WriteFiles = append(cc.WriteFiles, writeFile{
				Path:        "/etc/gitea-runner/job.sh",
				Permissions: "0755",
				Content:     o.JobScript,
			})
		}
		script, err := o.bootstrapScript()
		if err != nil {
			return nil, err
		}
		cc.WriteFiles = append(cc.WriteFiles, writeFile{
			Path:        "/usr/local/sbin/gav-bootstrap",
			Permissions: "0700",
			Content:     script,
		})
		cc.RunCmd = append(cc.RunCmd, "/usr/local/sbin/gav-bootstrap")
	}

	body, err := yaml.Marshal(cc)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString("#cloud-config\n")
	out.Write(body)
	return out.Bytes(), nil
}

// ConfigYAML renders the gitea-runner configuration file.
func (r *Runner) ConfigYAML() ([]byte, error) {
	labels := make([]string, 0, len(r.Labels))
	for _, label := range r.Labels {
		if strings.TrimSpace(label) != "" {
			labels = append(labels, strings.TrimSpace(label))
		}
	}
	cfg := runnerFile{
		Log: runnerLog{Level: "info"},
		Runner: runnerSection{
			File:     strings.TrimSuffix(r.HomeDir, "/") + "/.runner",
			Capacity: 1,
			Timeout:  humanDuration(r.Timeout),
			Insecure: r.Insecure,
			Labels:   labels,
		},
		Cache: runnerCache{Enabled: !r.DisableCache},
	}
	if r.WorkDir != "" {
		cfg.Host.WorkdirParent = strings.TrimSuffix(r.WorkDir, "/") + "/workspace"
	}
	return yaml.Marshal(cfg)
}

// bootstrapScript renders the root-only script that installs, registers and
// runs the one-job runner (or the local job script) and then powers the VM
// off.  The registration token is embedded with shell quoting; the file is
// created with mode 0700 so unprivileged job steps cannot read it.
func (o *Options) bootstrapScript() (string, error) {
	if o.Runner == nil && o.JobScript == "" {
		return "", nil
	}
	if o.Runner != nil && strings.TrimSpace(o.Runner.DownloadURL) == "" {
		return "", errors.New("runner download URL is empty; set GAV_RUNNER_DOWNLOAD_URL or check the runner version/architecture")
	}
	funcs := template.FuncMap{"sh": shellQuote}
	tmpl, err := template.New("bootstrap").Funcs(funcs).Parse(bootstrapTemplate)
	if err != nil {
		return "", err
	}

	data := bootstrapData{Job: o.JobScript != "", RunnerHome: "/var/lib/gitea-runner", DebugHold: o.DebugHold}
	if o.Runner != nil && o.JobScript == "" {
		r := o.Runner
		data.RunnerHome = r.HomeDir
		installPath := strings.TrimSuffix(r.InstallDir, "/") + "/" + r.Binary
		if strings.Contains(r.Binary, "/") {
			installPath = r.Binary
		}
		data.Runner = &bootstrapRunner{
			User:        r.User,
			Home:        r.HomeDir,
			Binary:      r.Binary,
			InstallPath: installPath,
			DownloadURL: r.DownloadURL,
			SHA256:      r.SHA256,
			Token:       r.RegistrationToken,
			InstanceURL: r.InstanceURL,
			RunnerName:  o.Hostname,
			LabelsCSV:   strings.Join(r.Labels, ","),
			Ephemeral:   r.Ephemeral,
			ExtraArgs:   strings.Join(r.ExtraArgs, " "),
			ConfigPath:  "/etc/gitea-runner/config.yaml",
		}
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, data); err != nil {
		return "", err
	}
	return out.String(), nil
}

func hasInstaller(installers []string, name string) bool {
	for _, installer := range installers {
		if strings.EqualFold(strings.TrimSpace(installer), name) {
			return true
		}
	}
	return false
}

func appendPackage(packages []string, name string) []string {
	for _, pkg := range packages {
		if pkg == name {
			return packages
		}
	}
	return append(packages, name)
}

// dockerInstallScript installs Docker CE from Docker's official apt
// repository.  It supports Debian and Ubuntu cloud images.
func dockerInstallScript(user string) string {
	group := ""
	if user != "" && user != "root" {
		group = "usermod -aG docker " + shellQuote(user)
	}
	return fmt.Sprintf(`set -eu
. /etc/os-release
case "${ID:-}" in
  debian|ubuntu) ;;
  *)
    echo "[gav] Docker official repository supports Debian/Ubuntu (found ${ID:-unknown})" >&2
    exit 1
    ;;
esac
install -m 0755 -d /etc/apt/keyrings
curl -fsSL "https://download.docker.com/linux/${ID}/gpg" -o /etc/apt/keyrings/docker.asc
chmod a+r /etc/apt/keyrings/docker.asc
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/${ID} ${VERSION_CODENAME} stable" > /etc/apt/sources.list.d/docker.list
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
systemctl enable --now docker
%s`, group)
}

// shellQuote wraps s in single quotes for safe interpolation into bash.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "3h"
	}
	return d.String()
}

// ---------------------------------------------------------------------------
// YAML document types
// ---------------------------------------------------------------------------

type metaData struct {
	InstanceID    string `yaml:"instance-id"`
	LocalHostname string `yaml:"local-hostname"`
}

type networkConfig struct {
	Version   int                       `yaml:"version"`
	Ethernets map[string]ethernetConfig `yaml:"ethernets"`
}

type ethernetConfig struct {
	Match       ethernetMatch `yaml:"match,omitempty"`
	SetName     string        `yaml:"set-name,omitempty"`
	DHCP4       bool          `yaml:"dhcp4"`
	DHCP6       bool          `yaml:"dhcp6,omitempty"`
	Addresses   []string      `yaml:"addresses,omitempty"`
	Routes      []route       `yaml:"routes,omitempty"`
	Nameservers *nameservers  `yaml:"nameservers,omitempty"`
	MTU         int           `yaml:"mtu,omitempty"`
}

type ethernetMatch struct {
	MACAddress string `yaml:"macaddress,omitempty"`
}

type route struct {
	To  string `yaml:"to"`
	Via string `yaml:"via"`
}

type nameservers struct {
	Addresses []string `yaml:"addresses"`
}

type cloudConfig struct {
	Hostname          string      `yaml:"hostname,omitempty"`
	PreserveHostname  bool        `yaml:"preserve_hostname"`
	ManageEtcHosts    bool        `yaml:"manage_etc_hosts"`
	PackageUpdate     bool        `yaml:"package_update"`
	Packages          []string    `yaml:"packages,omitempty"`
	SSHAuthorizedKeys []string    `yaml:"ssh_authorized_keys,omitempty"`
	Users             []cloudUser `yaml:"users,omitempty"`
	WriteFiles        []writeFile `yaml:"write_files,omitempty"`
	RunCmd            []string    `yaml:"runcmd,omitempty"`
	BootCmd           []string    `yaml:"bootcmd,omitempty"`
}

type cloudUser struct {
	Name              string   `yaml:"name"`
	Home              string   `yaml:"homedir,omitempty"`
	Gecos             string   `yaml:"gecos,omitempty"`
	Groups            []string `yaml:"groups,omitempty"`
	Shell             string   `yaml:"shell,omitempty"`
	Sudo              string   `yaml:"sudo,omitempty"`
	LockPasswd        bool     `yaml:"lock_passwd"`
	SSHAuthorizedKeys []string `yaml:"ssh_authorized_keys,omitempty"`
}

type writeFile struct {
	Path        string `yaml:"path"`
	Permissions string `yaml:"permissions,omitempty"`
	Content     string `yaml:"content"`
}

type runnerFile struct {
	Log    runnerLog     `yaml:"log"`
	Runner runnerSection `yaml:"runner"`
	Cache  runnerCache   `yaml:"cache"`
	Host   runnerHost    `yaml:"host,omitempty"`
}

type runnerLog struct {
	Level string `yaml:"level"`
}

type runnerSection struct {
	File     string   `yaml:"file"`
	Capacity int      `yaml:"capacity"`
	Timeout  string   `yaml:"timeout"`
	Insecure bool     `yaml:"insecure"`
	Labels   []string `yaml:"labels,omitempty"`
}

type runnerCache struct {
	Enabled bool `yaml:"enabled"`
}

type runnerHost struct {
	WorkdirParent string `yaml:"workdir_parent,omitempty"`
}

// ---------------------------------------------------------------------------
// bootstrap script
// ---------------------------------------------------------------------------

type bootstrapData struct {
	Job        bool
	RunnerHome string
	DebugHold  bool
	Runner     *bootstrapRunner
}

type bootstrapRunner struct {
	User        string
	Home        string
	Binary      string
	InstallPath string
	DownloadURL string
	SHA256      string
	Token       string
	InstanceURL string
	RunnerName  string
	LabelsCSV   string
	Ephemeral   bool
	ExtraArgs   string
	ConfigPath  string
}

const bootstrapTemplate = `#!/bin/bash
# Generated by gitea-actions-vm. This file is root-only (0700) because it
# contains the Gitea registration token.
set -euo pipefail

exec > >(tee -a /var/log/gav-bootstrap.log) 2>&1
echo "[gav] bootstrap starting on $(hostname) at $(date -Is)"

poweroff_now() {
  echo "[gav] powering off"
  sync || true
  /sbin/poweroff -f || /usr/sbin/poweroff -f || true
}

finish() {
  rc=$?
  echo "[gav] bootstrap finished with exit code ${rc}"
{{- if .DebugHold}}
  echo "[gav] GAV_DEBUG_HOLD is set; keeping the VM up. Read /var/log/gav-bootstrap.log over SSH."
  sleep 3600
{{- else}}
  poweroff_now
{{- end}}
}
trap finish EXIT
{{- if .Runner}}

RUNNER_USER={{sh .Runner.User}}
RUNNER_HOME={{sh .Runner.Home}}
RUNNER_BIN={{sh .Runner.Binary}}
RUNNER_PATH={{sh .Runner.InstallPath}}
RUNNER_URL={{sh .Runner.DownloadURL}}
RUNNER_SHA256={{sh .Runner.SHA256}}
REGISTRATION_TOKEN={{sh .Runner.Token}}
INSTANCE_URL={{sh .Runner.InstanceURL}}
RUNNER_NAME={{sh .Runner.RunnerName}}
RUNNER_LABELS={{sh .Runner.LabelsCSV}}
RUNNER_CONFIG={{sh .Runner.ConfigPath}}
RUNNER_EXTRA_ARGS={{sh .Runner.ExtraArgs}}

mkdir -p "$RUNNER_HOME"
chown "$RUNNER_USER:$RUNNER_USER" "$RUNNER_HOME" 2>/dev/null || true
if [ "$RUNNER_USER" != "root" ]; then
  chmod 0750 "$RUNNER_HOME" 2>/dev/null || true
fi

download_runner() {
  local url="$1" dest="$2" tmp="${2}.download"
  rm -f "$tmp"
  if command -v curl >/dev/null 2>&1; then
    if curl -fsSL --retry 2 --connect-timeout 20 -o "$tmp" "$url"; then
      mv -f "$tmp" "$dest"
      return 0
    fi
  fi
  if command -v wget >/dev/null 2>&1; then
    if wget -q -O "$tmp" "$url"; then
      mv -f "$tmp" "$dest"
      return 0
    fi
  fi
  # cloud-init requires python3, so it is always available as a fallback.
  python3 - "$url" "$tmp" <<'PY'
import sys, urllib.request
urllib.request.urlretrieve(sys.argv[1], sys.argv[2])
PY
  mv -f "$tmp" "$dest"
}

if [ ! -x "$RUNNER_PATH" ]; then
  if command -v "$RUNNER_BIN" >/dev/null 2>&1; then
    RUNNER_PATH="$(command -v "$RUNNER_BIN")"
  else
    mkdir -p "$(dirname "$RUNNER_PATH")"
    for attempt in 1 2 3 4 5; do
      echo "[gav] downloading $RUNNER_URL (attempt ${attempt})"
      if download_runner "$RUNNER_URL" "$RUNNER_PATH"; then
        break
      fi
      echo "[gav] download failed" >&2
      sleep 10
    done
    if [ ! -s "$RUNNER_PATH" ]; then
      echo "[gav] could not download the runner binary" >&2
      exit 1
    fi
    chmod 0755 "$RUNNER_PATH"
  fi
fi

if [ -n "$RUNNER_SHA256" ]; then
  echo "${RUNNER_SHA256}  ${RUNNER_PATH}" | sha256sum -c - || {
    echo "[gav] runner checksum mismatch" >&2
    exit 1
  }
fi

run_as_runner() {
  if [ "$RUNNER_USER" = "root" ]; then
    env HOME="$RUNNER_HOME" "$@"
  else
    runuser -u "$RUNNER_USER" -- env HOME="$RUNNER_HOME" "$@"
  fi
}

echo "[gav] registering runner ${RUNNER_NAME} with ${INSTANCE_URL}"
register_args=(register --no-interactive --instance "$INSTANCE_URL" \
  --token "$REGISTRATION_TOKEN" --name "$RUNNER_NAME" \
  --labels "$RUNNER_LABELS" --config "$RUNNER_CONFIG")
{{- if .Runner.Ephemeral}}
register_args+=(--ephemeral)
{{- end}}
run_as_runner "$RUNNER_PATH" "${register_args[@]}"

# The registration token is no longer needed once the runner has its own
# credentials; do not leave it around for job steps.
unset REGISTRATION_TOKEN
rm -f /usr/local/sbin/gav-bootstrap

echo "[gav] starting the runner daemon (one job, then exit)"
# shellcheck disable=SC2086
run_as_runner "$RUNNER_PATH" daemon --config "$RUNNER_CONFIG" ${RUNNER_EXTRA_ARGS}
echo "[gav] runner daemon exited"
{{- end}}
{{- if .Job}}

echo "[gav] running the local job script as the runner user"
runuser -u runner -- env HOME={{sh .RunnerHome}} bash /etc/gitea-runner/job.sh
echo "[gav] job script finished"
{{- end}}
`
