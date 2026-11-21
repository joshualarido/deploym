package vps

import (
	"math"
	"strings"
	"testing"
)

func TestParseHostAndDockerStats(t *testing.T) {
	raw := strings.Join([]string{
		"C\tapi\tstaging\t1234567\trunning\tUp 2 hours\tstaging.api.com\t\t2026-01-01T00:00:00Z\tcalvin\tscarlet-api-staging-1\tinit",
		"S\tscarlet-api-staging-1\t1.45%\t84MiB / 3.8GiB",
		"O\tpostgres\tpostgres:16\trunning\tUp 3 weeks\t5432/tcp\t",
		"S\tpostgres\t0.80%\t112MiB / 3.8GiB",
		"H\tmem\t1572864\t4194304\t524288\t2097152",
		"H\tdisk\t20971520\t41943040\t18874368\t/",
		"H\tdisk\t20971520\t41943040\t18874368\t/", // duplicate mount ignored
		"H\tdisk\t5242880\t20971520\t14680064\t/var/lib/docker",
		"H\tcpu\t2\t0.34\t0.29\t0.22\t1234567\tx86_64",
		"H\tcpupct\t18.4",
		"H\tsys\tprod-1\tUbuntu 24.04.1 LTS\t6.8.0-45-generic",
		"D\tImages\t8\t4\t3.42GB\t1.85GB (54%)",
		"D\tBuild Cache\t12\t0\t1.20GB\t1.20GB (100%)",
	}, "\n")

	cs, others, host := parseStatus(raw)
	if len(cs) != 1 || cs[0].CPU != "1.45%" || cs[0].Mem != "84MiB / 3.8GiB" {
		t.Fatalf("unexpected containers: %+v", cs)
	}
	if len(others) != 1 || others[0].CPU != "0.80%" || others[0].Mem != "112MiB / 3.8GiB" {
		t.Fatalf("unexpected others: %+v", others)
	}
	if !host.HasHost() {
		t.Fatal("expected HasHost() to be true")
	}
	if host.CPUCores != 2 || !host.HasCPUPct || host.CPUPct != 18.4 || host.Load1 != 0.34 || host.UptimeSec != 1234567 || host.Arch != "x86_64" {
		t.Fatalf("unexpected cpu stats: %+v", host)
	}
	if host.Hostname != "prod-1" || host.OS != "Ubuntu 24.04.1 LTS" || host.Kernel != "6.8.0-45-generic" {
		t.Fatalf("unexpected sys info: %+v", host)
	}
	if math.Abs(host.MemPct()-37.5) > 0.1 {
		t.Fatalf("MemPct = %.2f, want 37.5", host.MemPct())
	}
	if math.Abs(host.SwapPct()-25.0) > 0.1 {
		t.Fatalf("SwapPct = %.2f, want 25.0", host.SwapPct())
	}
	if host.Disk.Mount != "/" || host.Disk.Used != 20971520*1024 || host.Disk.Avail != 18874368*1024 {
		t.Fatalf("unexpected primary disk: %+v", host.Disk)
	}
	// Used / (Used + Avail) = 20 / 38 = 52.63%
	if math.Abs(host.Disk.Pct()-52.63) > 0.1 {
		t.Fatalf("Disk.Pct() = %.2f, want ~52.63", host.Disk.Pct())
	}
	if len(host.ExtraDisks) != 1 || host.ExtraDisks[0].Mount != "/var/lib/docker" {
		t.Fatalf("unexpected extra disks: %+v", host.ExtraDisks)
	}
	if len(host.DockerDisk) != 2 || host.DockerDisk[0].Type != "Images" || host.DockerDisk[1].Reclaimable != "1.20GB (100%)" {
		t.Fatalf("unexpected docker disk entries: %+v", host.DockerDisk)
	}
}
