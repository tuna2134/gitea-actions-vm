package cloudinit

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func testOptions() *Options {
	return &Options{
		Hostname:   "gav-abc123",
		InstanceID: "gav-00000000-0000-4000-8000-000000000000",
		SSHKeys:    []string{"ssh-ed25519 AAAAC3Nza test@example"},
		MAC:        "52:54:00:a8:7a:96",
		Address:    "192.168.122.150/24",
		Gateway:    "192.168.122.1",
		DNS:        []string{"192.168.122.1"},
		Runner: &Runner{
			InstanceURL:       "https://gitea.example.com",
			RegistrationToken: "registration-token",
			Binary:            "gitea-runner",
			InstallDir:        "/usr/local/bin",
			DownloadURL:       "https://dl.gitea.com/gitea-runner/5.2.0/gitea-runner-5.2.0-linux-amd64",
			User:              "runner",
			HomeDir:           "/var/lib/gitea-runner",
			WorkDir:           "/var/lib/gitea-runner",
			Labels:            []string{"ubuntu-24.04:host"},
			Timeout:           3 * time.Hour,
			Ephemeral:         true,
			DisableCache:      true,
		},
	}
}

func parseCloudConfig(t *testing.T, data []byte) map[string]any {
	t.Helper()
	text := string(data)
	if !strings.HasPrefix(text, "#cloud-config\n") {
		t.Fatalf("user-data does not start with #cloud-config:\n%s", text)
	}
	var out map[string]any
	if err := yaml.Unmarshal([]byte(strings.TrimPrefix(text, "#cloud-config\n")), &out); err != nil {
		t.Fatalf("parsing user-data: %v\n%s", err, text)
	}
	return out
}

func TestNetworkConfigIsStatic(t *testing.T) {
	opts := testOptions()
	data, err := opts.NetworkConfig()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version   int `yaml:"version"`
		Ethernets map[string]struct {
			Match struct {
				MACAddress string `yaml:"macaddress"`
			} `yaml:"match"`
			SetName   string   `yaml:"set-name"`
			DHCP4     bool     `yaml:"dhcp4"`
			Addresses []string `yaml:"addresses"`
			Routes    []struct {
				To  string `yaml:"to"`
				Via string `yaml:"via"`
			} `yaml:"routes"`
			Nameservers struct {
				Addresses []string `yaml:"addresses"`
			} `yaml:"nameservers"`
		} `yaml:"ethernets"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	eth, ok := doc.Ethernets["eth0"]
	if !ok {
		t.Fatalf("no eth0 in network-config:\n%s", data)
	}
	if doc.Version != 2 || eth.DHCP4 {
		t.Fatalf("network-config is not static v2:\n%s", data)
	}
	if eth.Match.MACAddress != "52:54:00:a8:7a:96" || eth.SetName != "eth0" {
		t.Errorf("unexpected ethernet match: %+v", eth)
	}
	if len(eth.Addresses) != 1 || eth.Addresses[0] != "192.168.122.150/24" {
		t.Errorf("addresses = %v", eth.Addresses)
	}
	if len(eth.Routes) != 1 || eth.Routes[0].To != "default" || eth.Routes[0].Via != "192.168.122.1" {
		t.Errorf("routes = %+v", eth.Routes)
	}
}

func TestMetaData(t *testing.T) {
	data, err := testOptions().MetaData()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]string
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["local-hostname"] != "gav-abc123" {
		t.Errorf("local-hostname = %q", doc["local-hostname"])
	}
	if doc["instance-id"] != "gav-00000000-0000-4000-8000-000000000000" {
		t.Errorf("instance-id = %q", doc["instance-id"])
	}
}

func TestUserDataRegistersEphemeralRunner(t *testing.T) {
	opts := testOptions()
	data, err := opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	cc := parseCloudConfig(t, data)

	files, ok := cc["write_files"].([]any)
	if !ok {
		t.Fatalf("no write_files in user-data:\n%s", data)
	}
	var bootstrap string
	for _, entry := range files {
		file := entry.(map[string]any)
		if file["path"] == "/usr/local/sbin/gav-bootstrap" {
			if file["permissions"] != "0700" {
				t.Errorf("bootstrap permissions = %v, want 0700", file["permissions"])
			}
			bootstrap = file["content"].(string)
		}
	}
	if bootstrap == "" {
		t.Fatalf("bootstrap script missing:\n%s", data)
	}
	for _, want := range []string{
		"register --no-interactive",
		"--ephemeral",
		"--labels",
		"ubuntu-24.04:host",
		"https://dl.gitea.com/gitea-runner/5.2.0/gitea-runner-5.2.0-linux-amd64",
		"registration-token",
		"poweroff",
	} {
		if !strings.Contains(bootstrap, want) {
			t.Errorf("bootstrap script does not contain %q", want)
		}
	}
	if strings.Contains(bootstrap, "registration-token'") == false {
		t.Error("registration token is not shell quoted")
	}

	if cc["runcmd"] == nil {
		t.Error("runcmd is missing")
	}
	if cc["hostname"] != "gav-abc123" {
		t.Errorf("hostname = %v", cc["hostname"])
	}
}

func TestRunnerConfigYAML(t *testing.T) {
	opts := testOptions()
	data, err := opts.Runner.ConfigYAML()
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Runner struct {
			File     string   `yaml:"file"`
			Capacity int      `yaml:"capacity"`
			Timeout  string   `yaml:"timeout"`
			Labels   []string `yaml:"labels"`
		} `yaml:"runner"`
		Cache struct {
			Enabled bool `yaml:"enabled"`
		} `yaml:"cache"`
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parsing runner config: %v\n%s", err, data)
	}
	if cfg.Runner.File != "/var/lib/gitea-runner/.runner" {
		t.Errorf("runner.file = %q", cfg.Runner.File)
	}
	if cfg.Runner.Capacity != 1 || cfg.Runner.Timeout != "3h0m0s" {
		t.Errorf("runner settings = %+v", cfg.Runner)
	}
	if len(cfg.Runner.Labels) != 1 || cfg.Runner.Labels[0] != "ubuntu-24.04:host" {
		t.Errorf("labels = %v", cfg.Runner.Labels)
	}
	if cfg.Cache.Enabled {
		t.Error("cache should be disabled")
	}
}

func TestJobScriptReplacesRunner(t *testing.T) {
	opts := testOptions()
	opts.JobScript = "#!/bin/bash\necho hello from the job\n"
	data, err := opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "gitea-runner-5.2.0") {
		t.Fatal("job script mode still installs the Gitea runner")
	}
	if !strings.Contains(text, "job.sh") || !strings.Contains(text, "hello from the job") {
		t.Fatal("job script is missing from user-data")
	}
}

func TestIdleVMHasNoBootstrap(t *testing.T) {
	opts := testOptions()
	opts.Runner = nil
	data, err := opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	cc := parseCloudConfig(t, data)
	if _, ok := cc["write_files"]; ok {
		t.Errorf("idle VM should not write files:\n%s", data)
	}
	if _, ok := cc["runcmd"]; ok {
		t.Errorf("idle VM should not have runcmd:\n%s", data)
	}
}

func TestFilesReturnsNoCloudLayout(t *testing.T) {
	files, err := testOptions().Files()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"meta-data", "user-data", "network-config"} {
		if len(files[name]) == 0 {
			t.Errorf("%s is empty", name)
		}
	}
}

func TestBootstrapScriptIsValidBash(t *testing.T) {
	opts := testOptions()
	opts.RunnerSudo = true
	data, err := opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	script := bootstrapFromUserData(t, data)
	if err := bashSyntaxCheck(script); err != nil {
		t.Fatalf("bootstrap script is not valid bash: %v\n%s", err, script)
	}
}

func TestRunnerSudoCanBeDisabled(t *testing.T) {
	opts := testOptions()
	opts.RunnerSudo = false
	data, err := opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "NOPASSWD") || strings.Contains(text, "ALL=(ALL)") {
		t.Fatalf("runner user still has sudo:\n%s", text)
	}
}

func bootstrapFromUserData(t *testing.T, data []byte) string {
	t.Helper()
	cc := parseCloudConfig(t, data)
	files, ok := cc["write_files"].([]any)
	if !ok {
		t.Fatal("no write_files")
	}
	for _, entry := range files {
		file := entry.(map[string]any)
		if file["path"] == "/usr/local/sbin/gav-bootstrap" {
			return file["content"].(string)
		}
	}
	t.Fatal("bootstrap script not found")
	return ""
}

func TestPackagesAreRendered(t *testing.T) {
	opts := testOptions()
	opts.Packages = []string{"git", "nodejs"}
	opts.PackageUpdate = true
	data, err := opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	cc := parseCloudConfig(t, data)
	if update, ok := cc["package_update"].(bool); !ok || !update {
		t.Errorf("package_update = %v, want true", cc["package_update"])
	}
	pkgs, ok := cc["packages"].([]any)
	if !ok || len(pkgs) != 2 || pkgs[0] != "git" || pkgs[1] != "nodejs" {
		t.Errorf("packages = %v, want [git nodejs]", cc["packages"])
	}
}

func TestNetworkConfigDHCP(t *testing.T) {
	opts := testOptions()
	opts.DHCP = true
	opts.Address = ""
	opts.Gateway = ""
	opts.DNS = nil
	data, err := opts.NetworkConfig()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version   int `yaml:"version"`
		Ethernets map[string]struct {
			DHCP4     bool     `yaml:"dhcp4"`
			Addresses []string `yaml:"addresses"`
			Routes    []route  `yaml:"routes"`
		} `yaml:"ethernets"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	eth, ok := doc.Ethernets["eth0"]
	if !ok {
		t.Fatalf("no eth0 in network-config:\n%s", data)
	}
	if !eth.DHCP4 {
		t.Errorf("dhcp4 = false:\n%s", data)
	}
	if len(eth.Addresses) != 0 || len(eth.Routes) != 0 {
		t.Errorf("DHCP config contains static address/route:\n%s", data)
	}
}

func TestUserDataUsesHomedirKey(t *testing.T) {
	data, err := testOptions().UserData()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Users []map[string]any `yaml:"users"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Users) != 1 {
		t.Fatalf("users = %+v", doc.Users)
	}
	if _, ok := doc.Users[0]["homedir"]; !ok {
		t.Fatalf("user has no homedir: %+v", doc.Users[0])
	}
	if _, ok := doc.Users[0]["home"]; ok {
		t.Fatalf("user still has the invalid 'home' key: %+v", doc.Users[0])
	}
}

func TestUserDataUsesConfiguredRunnerUser(t *testing.T) {
	opts := testOptions()
	opts.Runner.User = "ci"
	opts.Runner.HomeDir = "/home/ci"
	data, err := opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Users []map[string]any `yaml:"users"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Users) != 1 || doc.Users[0]["name"] != "ci" || doc.Users[0]["homedir"] != "/home/ci" {
		t.Fatalf("users = %+v", doc.Users)
	}
}

func TestUserDataRootRunnerUsesExistingRoot(t *testing.T) {
	opts := testOptions()
	opts.Runner.User = "root"
	opts.Runner.HomeDir = "/root"
	data, err := opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Users []map[string]any `yaml:"users"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Users) != 0 {
		t.Fatalf("root runner should not create a user: %+v", doc.Users)
	}
	script, err := opts.bootstrapScript()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, `if [ "$RUNNER_USER" = "root" ]`) {
		t.Fatal("bootstrap does not run the root user directly")
	}
	if !strings.Contains(script, `if [ "$RUNNER_USER" != "root" ]`) {
		t.Fatal("bootstrap does not guard the home directory chmod")
	}
}

func TestDockerInstallerAndSetupScript(t *testing.T) {
	opts := testOptions()
	opts.Packages = []string{"git", "nodejs"}
	opts.Installers = []string{"docker"}
	opts.SetupScript = "echo custom-setup"
	data, err := opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	cc := parseCloudConfig(t, data)
	pkgs, ok := cc["packages"].([]any)
	if !ok {
		t.Fatalf("packages = %v", cc["packages"])
	}
	foundCurl := false
	for _, pkg := range pkgs {
		if pkg == "curl" {
			foundCurl = true
		}
	}
	if !foundCurl {
		t.Fatalf("docker installer did not add curl: %v", pkgs)
	}
	run, ok := cc["runcmd"].([]any)
	if !ok {
		t.Fatalf("runcmd = %v", cc["runcmd"])
	}
	var dockerAt, setupAt, bootstrapAt = -1, -1, -1
	for i, raw := range run {
		text, _ := raw.(string)
		switch {
		case strings.Contains(text, "download.docker.com"):
			dockerAt = i
			for _, needle := range []string{"docker-ce", "usermod -aG docker", "'runner'"} {
				if !strings.Contains(text, needle) {
					t.Fatalf("docker script missing %q:\n%s", needle, text)
				}
			}
		case text == "echo custom-setup":
			setupAt = i
		case strings.Contains(text, "/usr/local/sbin/gav-bootstrap"):
			bootstrapAt = i
		}
	}
	if dockerAt < 0 || setupAt < 0 || bootstrapAt < 0 || !(dockerAt < setupAt && setupAt < bootstrapAt) {
		t.Fatalf("unexpected runcmd order: docker=%d setup=%d bootstrap=%d", dockerAt, setupAt, bootstrapAt)
	}

	opts.Runner.User = "root"
	opts.Runner.HomeDir = "/root"
	data, err = opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "usermod -aG docker") {
		t.Fatal("root runner should not be added to the docker group")
	}
}

func TestPreInstallScriptUsesBootcmd(t *testing.T) {
	opts := testOptions()
	opts.PreInstallScript = "echo pre-install"
	opts.SetupScript = "echo post-install"
	data, err := opts.UserData()
	if err != nil {
		t.Fatal(err)
	}
	cc := parseCloudConfig(t, data)
	boot, ok := cc["bootcmd"].([]any)
	if !ok || len(boot) != 1 || boot[0] != "echo pre-install" {
		t.Fatalf("bootcmd = %v", cc["bootcmd"])
	}
	run, ok := cc["runcmd"].([]any)
	if !ok {
		t.Fatalf("runcmd = %v", cc["runcmd"])
	}
	for _, raw := range run {
		if raw == "echo pre-install" {
			t.Fatal("pre-install script must not be in runcmd")
		}
	}
}
