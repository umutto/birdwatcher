package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// UI layout, pagination, and active-crawl polling defaults.
const (
	defaultPageSize  = 5
	defaultTermWidth = 80
	tickInterval     = 125 * time.Millisecond
	pollInterval     = 2 * time.Second
	pollEveryTicks   = int(pollInterval / tickInterval)
)

// UIOptions configures the interactive terminal UI.
type UIOptions struct {
	Client     *Client
	Input      io.Reader
	Output     io.Writer
	Hyperlinks bool
}

// RunUI starts the interactive Bubble Tea crawl browser and blocks until exit.
func RunUI(ctx context.Context, opts UIOptions) error {
	if opts.Client == nil {
		return errors.New("client cannot be nil")
	}

	progOpts := []tea.ProgramOption{tea.WithContext(ctx)}
	if opts.Input != nil {
		progOpts = append(progOpts, tea.WithInput(opts.Input))
	}
	if opts.Output != nil {
		progOpts = append(progOpts, tea.WithOutput(opts.Output))
	}

	if _, err := tea.NewProgram(newUIModel(opts), progOpts...).Run(); err != nil {
		if !errors.Is(err, tea.ErrProgramKilled) || ctx.Err() == nil {
			return fmt.Errorf("run ui: %w", err)
		}
	}

	return nil
}

// uiMode represents the active keyboard interaction mode of the crawl browser.
type uiMode int

// Interactive modes for the crawl browser action bar.
const (
	modeNormal uiMode = iota
	modeCreate
	modeConfirmDelete
)

// crawlsLoadedMsg carries the result of an asynchronous page fetch back to Update.
type crawlsLoadedMsg struct {
	page    int
	crawls  []Crawl
	hasNext bool
	err     error
}

// crawlCreatedMsg carries the result of an asynchronous crawl creation request.
type crawlCreatedMsg struct {
	err error
}

// crawlDeletedMsg carries the result of an asynchronous crawl deletion request.
type crawlDeletedMsg struct {
	err error
}

// tickMsg advances active crawl animations and triggers periodic background polls.
type tickMsg struct{}

// uiModel holds the Bubble Tea state for the interactive crawl browser.
type uiModel struct {
	// Configuration.
	client     *Client
	hyperlinks bool
	width      int

	// Crawl list and paging state.
	crawls  []Crawl
	page    int
	cursor  int
	hasNext bool
	loading bool
	listErr error

	// Active-crawl spinner and background polling state.
	animFrame  int
	tickActive bool

	// Inline create/delete action state.
	mode       uiMode
	input      textinput.Model
	deleteID   string
	submitting bool
	actionErr  error
}

// newUIModel initializes a uiModel with default dimensions, URL input, and loading state.
func newUIModel(opts UIOptions) uiModel {
	ti := textinput.New()
	ti.Prompt = "new url ❯ "
	ti.Placeholder = "www.example.com/guide"

	styles := ti.Styles()
	styles.Focused.Prompt = styleSelected
	styles.Focused.Placeholder = styleMuted
	styles.Cursor.Color = lipgloss.Color("6")
	ti.SetStyles(styles)

	m := uiModel{
		client:     opts.Client,
		hyperlinks: opts.Hyperlinks,
		width:      defaultTermWidth,
		loading:    true,
		input:      ti,
	}
	m.syncInputWidth()

	return m
}

// Init starts the initial crawl list fetch when the program launches.
func (m uiModel) Init() tea.Cmd {
	return m.fetchPageCmd(m.page)
}

// Update processes terminal events and async command results to advance the model state.
func (m uiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.syncInputWidth()
	case crawlsLoadedMsg:
		if msg.page != m.page {
			return m, nil
		}

		m.loading = false
		if msg.err != nil {
			m.listErr = msg.err
			return m, nil
		}

		m.listErr = nil
		m.crawls = msg.crawls
		m.hasNext = msg.hasNext
		m.cursor = max(0, min(m.cursor, len(m.crawls)-1))

		return m.syncTick()
	case crawlCreatedMsg:
		m.submitting = false
		if msg.err != nil {
			m.actionErr = msg.err
			return m, nil
		}

		m.mode = modeNormal
		m.actionErr = nil
		m.input.Blur()
		m.input.Reset()
		m.cursor = 0

		return m.loadPage(0)
	case crawlDeletedMsg:
		m.submitting = false
		m.mode = modeNormal
		m.deleteID = ""

		if msg.err != nil {
			if errors.Is(msg.err, ErrUnauthorized) {
				m.actionErr = ErrMissingAdminToken
			} else {
				m.actionErr = msg.err
			}
			return m, nil
		}

		m.actionErr = nil
		if len(m.crawls) <= 1 && m.page > 0 {
			return m.loadPage(m.page - 1)
		}

		return m.loadPage(m.page)
	case tickMsg:
		if !m.hasActiveCrawls() {
			m.tickActive = false
			return m, nil
		}

		m.animFrame++
		if !m.loading && m.animFrame%pollEveryTicks == 0 {
			return m, tea.Batch(m.fetchPageCmd(m.page), tickCmd())
		}

		return m, tickCmd()
	case tea.KeyPressMsg:
		switch m.mode {
		case modeCreate:
			return m.handleCreateKey(msg)
		case modeConfirmDelete:
			return m.handleConfirmDeleteKey(msg)
		default:
			return m.handleNormalKey(msg)
		}
	default:
		if m.mode == modeCreate && !m.submitting {
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, cmd
		}
	}

	return m, nil
}

// handleNormalKey processes key presses in the default list navigation mode.
func (m uiModel) handleNormalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		if m.cursor < len(m.crawls)-1 {
			m.cursor++
		}
	case "left", "h":
		if !m.loading && m.page > 0 {
			return m.loadPage(m.page - 1)
		}
	case "right", "l":
		if !m.loading && m.hasNext {
			return m.loadPage(m.page + 1)
		}
	case "r":
		if !m.loading {
			return m.loadPage(m.page)
		}
	case "n":
		m.mode = modeCreate
		m.actionErr = nil
		m.input.Reset()
		return m, m.input.Focus()
	case "d":
		if len(m.crawls) == 0 {
			return m, nil
		}

		selected := m.crawls[m.cursor]
		if selected.IsActive() {
			m.actionErr = errors.New("cannot delete an active crawl (409)")
			return m, nil
		}
		if !m.client.HasAdminKey() {
			m.actionErr = ErrMissingAdminToken
			return m, nil
		}

		m.mode = modeConfirmDelete
		m.deleteID = selected.ID
		m.actionErr = nil
	}

	return m, nil
}

// handleCreateKey processes key presses while entering a new crawl URL.
func (m uiModel) handleCreateKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "esc":
		if !m.submitting {
			m.mode = modeNormal
			m.actionErr = nil
			m.input.Blur()
			m.input.Reset()
		}
		return m, nil
	case "enter":
		if m.submitting {
			return m, nil
		}
		target := strings.TrimSpace(m.input.Value())
		if target == "" {
			m.actionErr = errors.New("url cannot be empty")
			return m, nil
		}

		m.submitting = true
		m.actionErr = nil

		return m, m.createCrawlCmd(target)
	default:
		if m.submitting {
			return m, nil
		}

		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)

		return m, cmd
	}
}

// handleConfirmDeleteKey processes key presses while confirming a crawl deletion.
func (m uiModel) handleConfirmDeleteKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "n", "esc":
		if !m.submitting {
			m.mode = modeNormal
			m.deleteID = ""
			m.actionErr = nil
		}
	case "y", "enter":
		if !m.submitting {
			m.submitting = true
			m.actionErr = nil
			return m, m.deleteCrawlCmd(m.deleteID)
		}
	}

	return m, nil
}

// loadPage transitions the model into a loading state for page and returns its fetch command.
func (m uiModel) loadPage(page int) (tea.Model, tea.Cmd) {
	if page != m.page {
		m.page = page
		m.cursor = 0
		m.hasNext = false
	}
	m.listErr = nil
	m.actionErr = nil
	m.loading = true

	return m, m.fetchPageCmd(m.page)
}

// hasActiveCrawls reports whether any crawl on the current page is pending or running.
func (m uiModel) hasActiveCrawls() bool {
	return slices.ContainsFunc(m.crawls, Crawl.IsActive)
}

// syncTick starts the active-crawl tick loop if needed and returns its command.
func (m uiModel) syncTick() (uiModel, tea.Cmd) {
	if !m.hasActiveCrawls() || m.tickActive {
		return m, nil
	}

	m.tickActive = true

	return m, tickCmd()
}

// syncInputWidth adjusts the URL text input viewport to fit alongside the inline action hints.
func (m *uiModel) syncInputWidth() {
	innerWidth := m.frameWidth() - 4
	hintsW := ansi.StringWidth(createActionHints())
	promptW := ansi.StringWidth(m.input.Prompt)
	m.input.SetWidth(max(1, innerWidth-promptW-hintsW-3))
}

// fetchPageCmd returns a Bubble Tea command that loads one page of crawls from the catalog API.
func (m uiModel) fetchPageCmd(page int) tea.Cmd {
	client := m.client
	limit := defaultPageSize + 1
	offset := page * defaultPageSize
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), defaultHTTPTimeout)
		defer cancel()

		crawls, err := client.ListCrawls(ctx, limit, offset)
		if err != nil {
			return crawlsLoadedMsg{page: page, err: err}
		}

		hasNext := len(crawls) > defaultPageSize
		if hasNext {
			crawls = crawls[:defaultPageSize]
		}

		return crawlsLoadedMsg{page: page, crawls: crawls, hasNext: hasNext}
	}
}

// createCrawlCmd returns a Bubble Tea command that starts a new crawl for targetURL.
func (m uiModel) createCrawlCmd(targetURL string) tea.Cmd {
	client := m.client
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), defaultHTTPTimeout)
		defer cancel()

		_, err := client.CreateCrawl(ctx, targetURL)

		return crawlCreatedMsg{err: err}
	}
}

// deleteCrawlCmd returns a Bubble Tea command that deletes the crawl identified by id.
func (m uiModel) deleteCrawlCmd(id string) tea.Cmd {
	client := m.client
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), defaultHTTPTimeout)
		defer cancel()

		err := client.DeleteCrawl(ctx, id)

		return crawlDeletedMsg{err: err}
	}
}

// tickCmd schedules the next active-crawl tick.
func tickCmd() tea.Cmd {
	return tea.Tick(tickInterval, func(time.Time) tea.Msg {
		return tickMsg{}
	})
}
