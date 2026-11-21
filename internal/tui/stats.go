package tui

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"scarlet/internal/config"
	"scarlet/internal/fleet"
	"scarlet/internal/vps"
)

func pctStyle(pct float64) lipgloss.Style {
	switch {
	case pct >= 85:
		return sRed
	case pct >= 70:
		return sYellow
	default:
		return sGreen
	}
}

func loadStyle(load float64, cores int) lipgloss.Style {
	if cores <= 0 {
		return sDim
	}
	ratio := load / float64(cores)
	switch {
	case ratio >= 1.2:
		return sRed
	case ratio >= 0.75:
		return sYellow
	default:
		return sGreen
	}
}

func meterBar(pct float64, width int) string {
	if width <= 0 {
		return ""
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := int(math.Round(pct / 100 * float64(width)))
	if filled > width {
		filled = width
	}
	return pctStyle(pct).Render(strings.Repeat("█", filled)) + sDim.Render(strings.Repeat("░", width-filled))
}

// FormatBytes formats a byte count as a human-readable IEC size (e.g. "1.7 GiB").
func FormatBytes(b uint64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
		tib = 1024 * gib
	)
	switch {
	case b >= tib:
		return fmt.Sprintf("%.1f TiB", float64(b)/tib)
	case b >= gib:
		v := float64(b) / gib
		if v >= 100 {
			return fmt.Sprintf("%.0f GiB", v)
		}
		return fmt.Sprintf("%.1f GiB", v)
	case b >= mib:
		v := float64(b) / mib
		if v >= 100 {
			return fmt.Sprintf("%.0f MiB", v)
		}
		return fmt.Sprintf("%.1f MiB", v)
	case b >= kib:
		return fmt.Sprintf("%.0f KiB", float64(b)/kib)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func formatBytesShort(b uint64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
		tib = 1024 * gib
	)
	switch {
	case b >= tib:
		return fmt.Sprintf("%.1fT", float64(b)/tib)
	case b >= gib:
		v := float64(b) / gib
		if v >= 100 {
			return fmt.Sprintf("%.0fG", v)
		}
		return fmt.Sprintf("%.1fG", v)
	case b >= mib:
		return fmt.Sprintf("%.0fM", float64(b)/mib)
	case b >= kib:
		return fmt.Sprintf("%.0fK", float64(b)/kib)
	default:
		return fmt.Sprintf("%dB", b)
	}
}

func formatUptime(sec int64) string {
	if sec <= 0 {
		return ""
	}
	d := sec / 86400
	h := (sec % 86400) / 3600
	m := (sec % 3600) / 60
	switch {
	case d > 0:
		return fmt.Sprintf("%dd %dh", d, h)
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	default:
		return fmt.Sprintf("%dm", max(1, m))
	}
}

// HostHealthCompact returns a compact single-line summary of host CPU, RAM and
// Disk health (e.g. "CPU 18% · RAM 1.7/4.0G (42%) · DISK 30.5/40.0G (76%)").
func HostHealthCompact(h vps.HostStats) string {
	if !h.HasHost() {
		return ""
	}
	var parts []string
	if h.HasCPUPct {
		parts = append(parts, sDim.Render("CPU ")+pctStyle(h.CPUPct).Render(fmt.Sprintf("%.0f%%", h.CPUPct)))
	} else if h.CPUCores > 0 {
		parts = append(parts, sDim.Render("LOAD ")+loadStyle(h.Load1, h.CPUCores).Render(fmt.Sprintf("%.2f", h.Load1)))
	}
	if h.MemTotal > 0 {
		pct := h.MemPct()
		parts = append(parts, sDim.Render("RAM ")+
			fmt.Sprintf("%s/%s ", formatBytesShort(h.MemUsed), formatBytesShort(h.MemTotal))+
			pctStyle(pct).Render(fmt.Sprintf("(%.0f%%)", pct)))
	}
	if h.Disk.Total > 0 {
		pct := h.Disk.Pct()
		parts = append(parts, sDim.Render("DISK ")+
			fmt.Sprintf("%s/%s ", formatBytesShort(h.Disk.Used), formatBytesShort(h.Disk.Total))+
			pctStyle(pct).Render(fmt.Sprintf("(%.0f%%)", pct)))
	}
	return strings.Join(parts, sDim.Render(" · "))
}

// HostHealthBar renders the resource health strip shown under a server's header
// on the Apps screen. Uses mini progress bars when there is horizontal room.
func HostHealthBar(h vps.HostStats, width int) string {
	if !h.HasHost() {
		return ""
	}
	if width > 0 && width < 96 {
		return " " + truncateStyled(HostHealthCompact(h), max(10, width-2))
	}
	var parts []string
	if h.HasCPUPct {
		s := sDim.Render("CPU ") + meterBar(h.CPUPct, 8) + " " + pctStyle(h.CPUPct).Render(fmt.Sprintf("%.0f%%", h.CPUPct))
		if h.CPUCores > 0 {
			s += sDim.Render(fmt.Sprintf(" (%dvCPU)", h.CPUCores))
		}
		parts = append(parts, s)
	} else if h.CPUCores > 0 {
		parts = append(parts, sDim.Render("CPU ")+loadStyle(h.Load1, h.CPUCores).Render(fmt.Sprintf("load %.2f", h.Load1))+
			sDim.Render(fmt.Sprintf(" (%dvCPU)", h.CPUCores)))
	}
	if h.MemTotal > 0 {
		pct := h.MemPct()
		parts = append(parts, sDim.Render("RAM ")+meterBar(pct, 8)+" "+
			fmt.Sprintf("%s/%s ", formatBytesShort(h.MemUsed), formatBytesShort(h.MemTotal))+
			pctStyle(pct).Render(fmt.Sprintf("(%.0f%%)", pct)))
	}
	if h.Disk.Total > 0 {
		pct := h.Disk.Pct()
		parts = append(parts, sDim.Render("DISK ")+meterBar(pct, 8)+" "+
			fmt.Sprintf("%s/%s ", formatBytesShort(h.Disk.Used), formatBytesShort(h.Disk.Total))+
			pctStyle(pct).Render(fmt.Sprintf("(%.0f%%)", pct)))
	}
	line := " " + strings.Join(parts, "   ")
	if width > 0 && lipgloss.Width(line) > width {
		return " " + truncateStyled(HostHealthCompact(h), max(10, width-2))
	}
	return line
}

func serverMetaLine(srv config.Server, h vps.HostStats) string {
	meta := []string{srv.String()}
	if h.OS != "" {
		meta = append(meta, h.OS)
	}
	if h.Arch != "" {
		meta = append(meta, h.Arch)
	}
	if up := formatUptime(h.UptimeSec); up != "" {
		meta = append(meta, "up "+up)
	}
	return strings.Join(meta, " · ")
}

// RenderServerStats formats a full per-server CPU, RAM, storage and container
// resource report for CLI output (`scarlet server stats`).
func RenderServerStats(name string, srv config.Server, ov *vps.Overview, width int) string {
	if width <= 0 {
		width = 100
	}
	head := sTitle.Render(name) + sDim.Render("  "+serverMetaLine(srv, ov.Host))
	return truncateStyled(head, width) + "\n\n" + renderServerStatsBody(ov, width)
}

func renderServerStatsBody(ov *vps.Overview, width int) string {
	if width <= 0 {
		width = 100
	}
	var b strings.Builder
	h := ov.Host

	// Resources
	b.WriteString(sDim.Render(" RESOURCES") + "\n")
	if !h.HasHost() {
		b.WriteString(sDim.Render("  No host metrics available (requires Linux /proc and df).") + "\n")
	} else {
		barW := 20
		if width < 84 {
			barW = 12
		}
		if h.HasCPUPct {
			detail := fmt.Sprintf("%d vCPU · load %.2f, %.2f, %.2f", h.CPUCores, h.Load1, h.Load5, h.Load15)
			if h.CPUCores == 0 {
				detail = fmt.Sprintf("load %.2f, %.2f, %.2f", h.Load1, h.Load5, h.Load15)
			}
			line := fmt.Sprintf("  %s %s %s  %s",
				pad("CPU", 10), meterBar(h.CPUPct, barW),
				pctStyle(h.CPUPct).Render(fmt.Sprintf("%5.1f%%", h.CPUPct)),
				sDim.Render(detail))
			b.WriteString(truncateStyled(line, width) + "\n")
		} else if h.CPUCores > 0 {
			line := fmt.Sprintf("  %s %s  %s",
				pad("CPU", 10),
				loadStyle(h.Load1, h.CPUCores).Render(fmt.Sprintf("load %.2f, %.2f, %.2f", h.Load1, h.Load5, h.Load15)),
				sDim.Render(fmt.Sprintf("%d vCPU", h.CPUCores)))
			b.WriteString(truncateStyled(line, width) + "\n")
		}
		if h.MemTotal > 0 {
			pct := h.MemPct()
			free := uint64(0)
			if h.MemTotal > h.MemUsed {
				free = h.MemTotal - h.MemUsed
			}
			line := fmt.Sprintf("  %s %s %s  %s %s",
				pad("RAM", 10), meterBar(pct, barW),
				pctStyle(pct).Render(fmt.Sprintf("%5.1f%%", pct)),
				fmt.Sprintf("%s / %s", FormatBytes(h.MemUsed), FormatBytes(h.MemTotal)),
				sDim.Render(fmt.Sprintf("(%s free)", FormatBytes(free))))
			b.WriteString(truncateStyled(line, width) + "\n")
		}
		if h.SwapTotal > 0 {
			pct := h.SwapPct()
			line := fmt.Sprintf("  %s %s %s  %s",
				pad("Swap", 10), meterBar(pct, barW),
				pctStyle(pct).Render(fmt.Sprintf("%5.1f%%", pct)),
				fmt.Sprintf("%s / %s", FormatBytes(h.SwapUsed), FormatBytes(h.SwapTotal)))
			b.WriteString(truncateStyled(line, width) + "\n")
		}
		disks := []vps.DiskStats{}
		if h.Disk.Total > 0 {
			disks = append(disks, h.Disk)
		}
		disks = append(disks, h.ExtraDisks...)
		for _, d := range disks {
			pct := d.Pct()
			label := "Disk " + d.Mount
			if len(label) > 10 {
				label = truncate(label, 10)
			}
			line := fmt.Sprintf("  %s %s %s  %s %s",
				pad(label, 10), meterBar(pct, barW),
				pctStyle(pct).Render(fmt.Sprintf("%5.1f%%", pct)),
				fmt.Sprintf("%s / %s", FormatBytes(d.Used), FormatBytes(d.Total)),
				sDim.Render(fmt.Sprintf("(%s free)", FormatBytes(d.Avail))))
			b.WriteString(truncateStyled(line, width) + "\n")
		}
	}

	// Docker storage breakdown
	if len(h.DockerDisk) > 0 {
		b.WriteString("\n" + sDim.Render(" DOCKER STORAGE") + "\n")
		for _, d := range h.DockerDisk {
			counts := fmt.Sprintf("%s total (%s active)", d.TotalCount, d.Active)
			reclaim := sDim.Render("reclaimable " + d.Reclaimable)
			if !strings.HasPrefix(d.Reclaimable, "0B") && h.Disk.Pct() >= 70 {
				reclaim = sYellow.Render("reclaimable " + d.Reclaimable)
			}
			line := fmt.Sprintf("  %s %s %s  %s",
				pad(truncate(d.Type, 16), 16),
				sDim.Render(pad(counts, 22)),
				pad(d.Size, 10),
				reclaim)
			b.WriteString(truncateStyled(line, width) + "\n")
		}
	}

	// Per-container breakdown
	rows := containerRows(ov)
	running := 0
	for _, r := range rows {
		if r.running {
			running++
		}
	}
	stopped := len(rows) - running
	summary := fmt.Sprintf(" CONTAINERS (%d running", running)
	if stopped > 0 {
		summary += fmt.Sprintf(", %d stopped", stopped)
	}
	summary += ")"
	b.WriteString("\n" + sDim.Render(summary) + "\n")
	if len(rows) == 0 {
		b.WriteString(sDim.Render("  No containers on this server.") + "\n")
		return b.String()
	}

	nameW := 26
	if width < 92 {
		nameW = 20
	}
	hdr := fmt.Sprintf("  %s %s %s %s %s",
		pad("NAME", nameW), pad("KIND", 9), pad("CPU", 8), pad("MEM", 20), "STATUS")
	b.WriteString(sDim.Render(truncate(hdr, width)) + "\n")
	for _, r := range rows {
		cpu := r.cpu
		if cpu == "" {
			cpu = "—"
		}
		mem := r.mem
		if mem == "" {
			mem = "—"
		}
		line := fmt.Sprintf("  %s %s %s %s %s %s",
			dot(r.running),
			pad(truncate(r.name, nameW-2), nameW-2),
			sDim.Render(pad(r.kind, 9)),
			pad(cpu, 8),
			pad(truncate(mem, 20), 20),
			sDim.Render(r.status))
		b.WriteString(truncateStyled(line, width) + "\n")
	}
	return b.String()
}

type containerRow struct {
	name    string
	kind    string
	running bool
	cpu     string
	mem     string
	memB    uint64
	status  string
}

func containerRows(ov *vps.Overview) []containerRow {
	var rows []containerRow
	for _, c := range ov.Containers {
		rows = append(rows, containerRow{
			name:    c.App + "/" + c.Env,
			kind:    "scarlet",
			running: c.Running(),
			cpu:     c.CPU,
			mem:     c.Mem,
			memB:    parseDockerMem(c.Mem),
			status:  c.Status,
		})
	}
	for _, o := range ov.Others {
		rows = append(rows, containerRow{
			name:    o.Name,
			kind:    "other",
			running: o.State == "running",
			cpu:     o.CPU,
			mem:     o.Mem,
			memB:    parseDockerMem(o.Mem),
			status:  o.Status,
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].running != rows[j].running {
			return rows[i].running
		}
		if rows[i].memB != rows[j].memB {
			return rows[i].memB > rows[j].memB
		}
		return rows[i].name < rows[j].name
	})
	return rows
}

// parseDockerMem parses the used portion of Docker's MemUsage (e.g. "84.2MiB / 3.8GiB").
func parseDockerMem(s string) uint64 {
	used, _, _ := strings.Cut(strings.TrimSpace(s), "/")
	used = strings.TrimSpace(used)
	if used == "" {
		return 0
	}
	units := []struct {
		suffix string
		mult   float64
	}{
		{"TiB", 1024 * 1024 * 1024 * 1024},
		{"GiB", 1024 * 1024 * 1024},
		{"MiB", 1024 * 1024},
		{"KiB", 1024},
		{"TB", 1e12},
		{"GB", 1e9},
		{"MB", 1e6},
		{"kB", 1e3},
		{"B", 1},
	}
	for _, u := range units {
		if strings.HasSuffix(used, u.suffix) {
			num := strings.TrimSpace(strings.TrimSuffix(used, u.suffix))
			if v, err := strconv.ParseFloat(num, 64); err == nil {
				return uint64(v * u.mult)
			}
		}
	}
	return 0
}

// ---- TUI sub-screen for individual server stats ----

type serverStats struct {
	id      int
	srvIdx  int
	server  fleet.Server
	ov      *vps.Overview
	err     error
	loading bool
	offset  int
	from    screen
}

type statsDataMsg struct {
	id     int
	srvIdx int
	ov     *vps.Overview
	err    error
}

func newServerStats(id, srvIdx int, s fleet.Server, initial *vps.Overview, from screen) *serverStats {
	return &serverStats{
		id:      id,
		srvIdx:  srvIdx,
		server:  s,
		ov:      initial,
		loading: true,
		from:    from,
	}
}

func (st *serverStats) load() tea.Cmd {
	id, idx, s := st.id, st.srvIdx, st.server
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ov, err := vps.LoadServerStats(ctx, s.Name, s.Server)
		return statsDataMsg{id: id, srvIdx: idx, ov: ov, err: err}
	}
}

func (st *serverStats) view(spin string, width, height int) string {
	var b strings.Builder
	head := sTitle.Render("scarlet") + sDim.Render(" › ") + sSel.Render(st.server.Name) + sDim.Render(" › stats")
	if st.ov != nil {
		head += sDim.Render("  " + serverMetaLine(st.server.Server, st.ov.Host))
	} else {
		head += sDim.Render("  " + st.server.Server.String())
	}
	if st.loading {
		head += "  " + spin
	}
	b.WriteString(truncateStyled(head, width) + "\n\n")

	if st.err != nil && st.ov == nil {
		b.WriteString(sRed.Render(" Can't reach "+st.server.Name+": "+st.err.Error()) + "\n")
		b.WriteString("\n" + sDim.Render(" r retry · esc back · q quit"))
		return b.String()
	}
	if st.ov == nil {
		b.WriteString(sDim.Render(" Loading server stats…") + "\n")
		b.WriteString("\n" + sDim.Render(" esc back · q quit"))
		return b.String()
	}

	body := renderServerStatsBody(st.ov, width)
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	if st.err != nil {
		lines = append([]string{sRed.Render(" refresh failed: " + st.err.Error()), ""}, lines...)
	}

	// Viewport height: total height minus breadcrumb(2) minus footer(2)
	viewH := max(5, height-4)
	if st.offset > max(0, len(lines)-viewH) {
		st.offset = max(0, len(lines)-viewH)
	}
	end := min(len(lines), st.offset+viewH)
	for i := st.offset; i < end; i++ {
		b.WriteString(lines[i] + "\n")
	}

	help := " r refresh · esc back · q quit"
	if st.from == scrServers {
		help = " a apps · r refresh · esc back · q quit"
	}
	if len(lines) > viewH {
		help = " j/k scroll ·" + help
	}
	b.WriteString("\n" + sDim.Render(truncate(help, width)))
	return b.String()
}
