package cli

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Frame layout and identifier formatting bounds.
const (
	minFrameWidth = 44
	maxFrameWidth = 100
	shortIDLength = 12
	ellipsis      = "…"
)

// Package-level Lip Gloss styles for the crawl browser UI.
var (
	styleBold      = lipgloss.NewStyle().Bold(true)
	styleMuted     = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styleBorder    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styleSelected  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))
	stylePending   = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	styleRunning   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	styleCompleted = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	styleFailed    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	styleCancelled = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styleError     = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
)

// Braille spinner frames cycled while a crawl is active.
var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// View renders the current UI state into a declarative Bubble Tea view.
func (m uiModel) View() tea.View {
	fw := m.frameWidth()
	innerWidth := fw - 4
	rule := strings.Repeat("─", fw-2)

	top := styleBorder.Render("┌" + rule + "┐")
	mid := styleBorder.Render("├" + rule + "┤")
	bottom := styleBorder.Render("└" + rule + "┘")

	prompt := styleCompleted.Render("❯") + " " + styleBold.Render("birdwatcher") + "  " + styleMuted.Render(m.client.baseURL)
	var activity string
	switch {
	case m.loading:
		activity = styleMuted.Render("loading")
	case m.hasActiveCrawls():
		activity = styleCompleted.Render("live")
	default:
		activity = styleMuted.Render("idle")
	}

	prev, next := "‹", "›"
	if m.page == 0 {
		prev = styleMuted.Render(prev)
	}
	if !m.hasNext {
		next = styleMuted.Render(next)
	}
	pager := fmt.Sprintf("%s page %d %s", prev, m.page+1, next)

	lines := []string{
		splitLine(prompt, activity, fw),
		top,
		frameLine(splitLine(styleBold.Render("CRAWLS"), pager, innerWidth), innerWidth),
		mid,
	}

	switch {
	case len(m.crawls) == 0 && m.loading:
		lines = append(lines, frameLine(styleMuted.Render("  loading crawls..."), innerWidth))
	case len(m.crawls) == 0:
		lines = append(lines, frameLine(styleMuted.Render("  no crawls yet — press [n] to start one"), innerWidth))
	default:
		for i, c := range m.crawls {
			if i > 0 {
				lines = append(lines, frameLine("", innerWidth))
			}
			for _, line := range m.renderCrawlRow(c, i == m.cursor, innerWidth) {
				lines = append(lines, frameLine(line, innerWidth))
			}
		}
	}

	var status string
	switch {
	case m.actionErr != nil:
		status = styleError.Render(m.actionErr.Error())
	case m.listErr != nil:
		status = styleError.Render(m.listErr.Error())
	case m.loading:
		status = styleMuted.Render("loading...")
	default:
		status = styleMuted.Render("ready")
	}

	lines = append(lines,
		mid,
		frameLine(m.renderActionBar(innerWidth), innerWidth),
		bottom,
		splitLine(status, styleMuted.Render("↑↓ move · ←→ page · n · d · r · q"), fw),
	)

	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true

	return v
}

// frameWidth returns the clamped outer frame width for the current terminal size.
func (m uiModel) frameWidth() int {
	w := m.width
	if w <= 0 {
		w = defaultTermWidth
	}

	return min(max(w, minFrameWidth), maxFrameWidth)
}

// renderCrawlRow formats a single crawl entry as two inner lines for the crawl list.
func (m uiModel) renderCrawlRow(c Crawl, selected bool, innerWidth int) []string {
	icon, label, style := stateStyle(c.State)
	if c.IsActive() {
		icon = spinnerFrames[m.animFrame%len(spinnerFrames)]
	}
	pointer := "  "
	targetURL := displayURL(c.TargetURL)

	if selected {
		pointer = styleSelected.Render("▸ ")
		targetURL = styleBold.Render(targetURL)
	}

	line1 := splitLine(pointer+style.Render(icon)+" "+targetURL, style.Render(label), innerWidth)
	line2 := splitLine(
		"    "+styleMuted.Render(fmt.Sprintf("%d pages · %d species", c.PagesCrawledCount, c.UniqueSpeciesCount)),
		m.formatCrawlLink(c.ID),
		innerWidth,
	)

	return []string{line1, line2}
}

// formatCrawlLink formats the short crawl ID as a TTY-gated OSC 8 link when enabled.
func (m uiModel) formatCrawlLink(id string) string {
	label := styleMuted.Render(shortID(id) + " ↗")
	if link := CrawlWebURL(m.client.baseURL, id); m.hyperlinks && link != "" {
		return ansi.SetHyperlink(link) + label + ansi.ResetHyperlink()
	}

	return label
}

// renderActionBar formats the bottom action bar for the current interaction mode.
func (m uiModel) renderActionBar(innerWidth int) string {
	switch m.mode {
	case modeCreate:
		if m.submitting {
			return styleMuted.Render("creating crawl...")
		}

		return splitLine(m.input.View(), createActionHints(), innerWidth)
	case modeConfirmDelete:
		if m.submitting {
			return styleMuted.Render("deleting crawl...")
		}

		return styleError.Render("!") + " delete " + styleBold.Render(shortID(m.deleteID)) + "?  " +
			formatKeyHint("y", "yes") + "   " + formatKeyHint("n", "no")
	default:
		deleteHint := formatKeyHint("d", "delete")
		if !m.client.HasAdminKey() || len(m.crawls) == 0 || m.crawls[m.cursor].IsActive() {
			deleteHint = styleMuted.Render("[d] delete")
		}

		return strings.Join([]string{
			formatKeyHint("n", "new"),
			deleteHint,
			formatKeyHint("r", "refresh"),
			formatKeyHint("q", "quit"),
		}, "   ")
	}
}

// createActionHints returns the styled submit/cancel hints for the inline URL prompt.
func createActionHints() string {
	return formatKeyHint("enter", "submit") + "  " + formatKeyHint("esc", "cancel")
}

// formatKeyHint styles a keyboard shortcut and its description for the action bar.
func formatKeyHint(key, label string) string {
	return styleBold.Render("["+key+"]") + " " + styleMuted.Render(label)
}

// stateStyle returns the icon, display label, and Lip Gloss style for a crawl state.
func stateStyle(state CrawlState) (icon, label string, style lipgloss.Style) {
	switch state {
	case CrawlStatePending:
		return "◌", "pending", stylePending
	case CrawlStateRunning:
		return "⠋", "running", styleRunning
	case CrawlStateCompleted:
		return "✓", "done", styleCompleted
	case CrawlStateFailed:
		return "✗", "failed", styleFailed
	case CrawlStateCancelled:
		return "⊘", "cancelled", styleCancelled
	default:
		return "?", string(state), styleMuted
	}
}

// shortID returns the last 12 characters of a UUIDv7, or the full string if shorter.
func shortID(id string) string {
	if len(id) <= shortIDLength {
		return id
	}

	return id[len(id)-shortIDLength:]
}

// displayURL strips the scheme and trailing slash from raw for compact display.
func displayURL(raw string) string {
	trimmed := strings.TrimSuffix(raw, "/")

	if after, ok := strings.CutPrefix(trimmed, "https://"); ok {
		return after
	}

	if after, ok := strings.CutPrefix(trimmed, "http://"); ok {
		return after
	}

	return trimmed
}

// splitLine arranges left and right segments within width cells, truncating left if needed.
func splitLine(left, right string, width int) string {
	rightW := ansi.StringWidth(right)
	if rightW >= width {
		return ansi.Truncate(right, width, ellipsis)
	}

	maxLeft := max(0, width-rightW-2)

	if ansi.StringWidth(left) > maxLeft {
		left = ansi.Truncate(left, maxLeft, ellipsis)
	}

	gap := max(0, width-ansi.StringWidth(left)-rightW)

	return left + strings.Repeat(" ", gap) + right
}

// frameLine wraps content inside left and right box borders padded to innerWidth cells.
func frameLine(content string, innerWidth int) string {
	if ansi.StringWidth(content) > innerWidth {
		content = ansi.Truncate(content, innerWidth, ellipsis)
	}

	padding := strings.Repeat(" ", max(0, innerWidth-ansi.StringWidth(content)))
	border := styleBorder.Render("│")

	return border + " " + content + padding + " " + border
}
