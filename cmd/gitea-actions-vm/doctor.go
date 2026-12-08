package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gitea-actions-vm/internal/ipam"
	"gitea-actions-vm/internal/osdb"
	"gitea-actions-vm/internal/pool"
	"gitea-actions-vm/internal/storage"
)

type checkResult struct {
	name    string
	ok      bool
	warning bool
	detail  string
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, logger, err := loadConfig(nil)
	if err != nil {
		fmt.Printf("FAIL  configuration        %v\n", err)
		return err
	}

	results := []checkResult{}
	add := func(name string, ok bool, detail string) {
		results = append(results, checkResult{name: name, ok: ok, detail: detail})
	}
	warn := func(name, detail string) {
		results = append(results, checkResult{name: name, ok: true, warning: true, detail: detail})
	}

	add("configuration", true, fmt.Sprintf("os=%s network=%s", cfg.OSID, cfg.NetworkDescription()))

	// The state directory must be writable by the controller (it holds
	// state.json and nothing else).
	if err := os.MkdirAll(cfg.StateDir, 0o755); err != nil {
		add("state directory", false, fmt.Sprintf("%s: %v", cfg.StateDir, err))
	} else if probe, err := os.CreateTemp(cfg.StateDir, ".gav-probe-"); err != nil {
		add("state directory", false, fmt.Sprintf("%s is not writable: %v", cfg.StateDir, err))
	} else {
		probe.Close()
		os.Remove(probe.Name())
		add("state directory", true, cfg.StateDir)
	}

	// osinfo database and the requested OS.
	db, dbPath, dbErr := osdb.Load(cfg.OSInfoDB)
	if dbErr != nil {
		add("osinfo database", false, dbErr.Error())
	} else if cfg.BaseImage == "" {
		// UI-managed catalogs are validated per image below; the default
		// GAV_OS_ID is only a seed value.
		add("osinfo database", true, dbPath)
	} else if _, lookupErr := db.Lookup(cfg.OSID); lookupErr != nil {
		add("osinfo database", false, fmt.Sprintf("%s does not contain %q: %v", dbPath, cfg.OSID, lookupErr))
	} else {
		add("osinfo database", true, fmt.Sprintf("%s (%s)", dbPath, cfg.OSID))
	}

	// IP pool (the global default; profiles may override it).
	hasIP := cfg.IPRange != "" || cfg.IPCIDR != "" || cfg.IPGateway != ""
	switch {
	case hasIP:
		alloc, err := ipam.NewAllocator(cfg.IPRange, cfg.IPCIDR, cfg.IPGateway, cfg.MACPrefix, cfg.IPExclude)
		if err != nil {
			add("ip pool", false, err.Error())
			break
		}
		detail := fmt.Sprintf("%s, %d usable, gateway %s, dns %s",
			cfg.IPRange, alloc.Usable(), alloc.Gateway(), strings.Join(cfg.DNS(), ","))
		if alloc.Usable() < cfg.PoolSize {
			add("ip pool", false, detail+" (smaller than GAV_POOL_SIZE)")
		} else {
			add("ip pool", true, detail)
		}
	case cfg.DHCP:
		add("ip pool", true, "DHCP (addresses assigned by the network)")
	default:
		add("ip pool", true, "no global static pool; profiles must provide IP/DHCP settings")
	}

	// Seed generation is pure Go; this proves go-diskfs can write an image.
	if size, err := sampleSeed(); err != nil {
		add("cloud-init seed", false, err.Error())
	} else {
		add("cloud-init seed", true, fmt.Sprintf("ISO9660 cidata image built (%d bytes)", size))
	}

	// libvirt connection and (via Prepare) the storage pool.
	manager, err := pool.New(cfg, logger)
	if err != nil {
		add("libvirt", false, err.Error())
		printChecks(results)
		return errors.New("doctor found problems")
	}
	defer manager.Close()

	catalogSnapshot := manager.Catalog().Snapshot()
	add("catalog", true, fmt.Sprintf("%s (%d images, %d profiles)", cfg.CatalogFile, len(catalogSnapshot.Images), len(catalogSnapshot.Profiles)))
	add("scheduling", true, fmt.Sprintf("%s (maxVms %d)", catalogSnapshot.Mode, catalogSnapshot.MaxVMs))
	for _, image := range catalogSnapshot.Images {
		if info, err := storage.InspectImage(image.Path); err != nil {
			add("image "+image.ID, false, err.Error())
		} else {
			add("image "+image.ID, true, fmt.Sprintf("%s (%s, virtual %s)", image.Path, info.Format, humanBytes(info.VirtualSize)))
		}
	}
	for _, profile := range catalogSnapshot.Profiles {
		if err := manager.ValidateProfile(profile); err != nil {
			add("profile network "+profile.Name, false, err.Error())
			continue
		}
		net, err := pool.ResolveNetwork(cfg, profile)
		if err != nil {
			add("profile network "+profile.Name, false, err.Error())
			continue
		}
		if net.DHCP {
			add("profile network "+profile.Name, true, net.Connection()+" (DHCP)")
		} else {
			add("profile network "+profile.Name, true, fmt.Sprintf("%s (%s, gateway %s)", net.Connection(), net.Range, net.Gateway))
		}
	}

	if err := manager.Prepare(); err != nil {
		add("libvirt", true, cfg.LibvirtURI)
		add("storage pool", false, err.Error())
	} else {
		add("libvirt", true, cfg.LibvirtURI)
		add("storage pool", true, fmt.Sprintf("%s at %s", cfg.StoragePool, cfg.StorageDir))
	}

	if len(catalogSnapshot.Profiles) == 0 {
		warn("catalog", "no profiles yet; add an image and label profile in the Web UI")
	}

	// Network attachment points: the global default plus per-profile bridges.
	checkedBridges := map[string]bool{}
	checkBridge := func(name, owner string) {
		if name == "" || checkedBridges[name] {
			return
		}
		checkedBridges[name] = true
		label := "bridge"
		if owner != "" {
			label = "bridge " + owner
		}
		link := filepath.Join("/sys/class/net", name)
		if _, err := os.Stat(link); err != nil {
			add(label, false, fmt.Sprintf("host bridge %s does not exist", name))
		} else if _, err := os.Stat(filepath.Join(link, "bridge")); err != nil {
			warn(label, fmt.Sprintf("%s exists but does not look like a Linux bridge", name))
		} else {
			add(label, true, name)
		}
	}
	needsGlobal := false
	for _, profile := range catalogSnapshot.Profiles {
		if profile.Bridge == "" {
			needsGlobal = true
			break
		}
	}
	if len(catalogSnapshot.Profiles) == 0 {
		add("network", true, "no profiles yet; configure bridge/network in the Web UI")
	} else if !needsGlobal {
		add("network", true, "all profiles provide their own bridge")
	} else if cfg.Bridge != "" {
		checkBridge(cfg.Bridge, "")
	} else if cfg.Network != "" {
		exists, err := manager.NetworkExists(cfg.Network)
		if err != nil {
			add("libvirt network", false, err.Error())
		} else if !exists {
			add("libvirt network", false, fmt.Sprintf("%q is not defined", cfg.Network))
		} else {
			add("libvirt network", true, cfg.Network)
		}
	} else {
		add("network", true, "no global network; profiles must provide a bridge or libvirt network")
	}
	for _, profile := range catalogSnapshot.Profiles {
		checkBridge(profile.Bridge, profile.Name)
	}

	printChecks(results)

	for _, r := range results {
		if !r.ok {
			return errors.New("doctor found problems")
		}
	}
	return nil
}

func printChecks(results []checkResult) {
	for _, r := range results {
		status := "PASS"
		switch {
		case !r.ok:
			status = "FAIL"
		case r.warning:
			status = "WARN"
		}
		fmt.Printf("%-5s %-18s %s\n", status, r.name, r.detail)
	}
}

func humanBytes(value uint64) string {
	const (
		miB = 1 << 20
		giB = 1 << 30
		tiB = 1 << 40
	)
	switch {
	case value >= tiB:
		return fmt.Sprintf("%.1fTiB", float64(value)/float64(tiB))
	case value >= giB:
		return fmt.Sprintf("%.1fGiB", float64(value)/float64(giB))
	case value >= miB:
		return fmt.Sprintf("%.0fMiB", float64(value)/float64(miB))
	}
	return fmt.Sprintf("%dB", value)
}
