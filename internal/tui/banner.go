package tui

import (
	"strings"
	"sync"

	"github.com/charmbracelet/lipgloss"
)

const bannerGap = 4 // columns between the art and the text beside it

var (
	bannerOnce  sync.Once
	bannerLines []string
	bannerW     int
)

// bannerArtLines renders the colored art once; every cell keeps its own
// color, with runs of the same color sharing one style.
func bannerArtLines() []string {
	bannerOnce.Do(func() {
		for _, l := range bannerArt {
			bannerW = max(bannerW, lipgloss.Width(l))
		}
		for y, l := range bannerArt {
			cells := []rune(l)
			cols := bannerColors[y]
			var b strings.Builder
			run, runColor := "", ""
			flush := func() {
				if run == "" {
					return
				}
				if runColor == "" {
					b.WriteString(run)
				} else {
					b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#" + runColor)).Render(run))
				}
				run = ""
			}
			for x, r := range cells {
				c := cols[x*6 : x*6+6]
				if c == "......" {
					c = ""
				}
				if c != runColor {
					flush()
					runColor = c
				}
				run += string(r)
			}
			flush()
			bannerLines = append(bannerLines, pad(b.String(), bannerW))
		}
	})
	return bannerLines
}

// bannerSize is the width and height the banner needs, text included.
func bannerSize(side []string) (int, int) {
	bannerArtLines()
	w := 0
	for _, s := range side {
		w = max(w, lipgloss.Width(s))
	}
	return bannerW + bannerGap + w, len(bannerArt)
}

// banner puts the art on the left with side vertically centered next to it.
func banner(side []string) string {
	art := bannerArtLines()
	top := (len(art) - len(side)) / 2
	var b strings.Builder
	for y, l := range art {
		line := l
		if i := y - top; i >= 0 && i < len(side) {
			line += strings.Repeat(" ", bannerGap) + side[i]
		}
		b.WriteString(strings.TrimRight(line, " ") + "\n")
	}
	return b.String()
}
