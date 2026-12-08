package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// UI layout and pagination defaults.
const (
	defaultPageSize  = 5
	defaultTermWidth = 80
)

// UIOptions configures the interactive terminal UI.
type UIOptions struct {
	Client     *Client
	WebURL     string
	Input      io.Reader
	Output     io.Writer
	Hyperlinks bool
}

// RunUI starts the interactive Bubble Tea crawl browser and blocks until exit.
func RunUI(ctx context.Context, opts UIOptions) error {
	if opts.Client == nil {
		return errors.New("client cannot be nil")
	}

	opts.WebURL = strings.TrimSpace(opts.WebURL)
	if opts.WebURL != "" {
		normalized, err := NormalizeURL(opts.WebURL)
		if err != nil {
			return fmt.Errorf("normalize web url: %w", err)
		}
		opts.WebURL = normalized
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

// crawlsLoadedMsg carries the result of an asynchronous page fetch back to Update.
type crawlsLoadedMsg struct {
	page    int
	crawls  []Crawl
	hasNext bool
	err     error
}

// uiModel holds the Bubble Tea state for the interactive crawl browser.
type uiModel struct {
	client     *Client
	webURL     string
	hyperlinks bool
	width      int
	height     int
	page       int
	cursor     int
	crawls     []Crawl
	hasNext    bool
	loading    bool
	err        error
}

// newUIModel initializes a uiModel with default dimensions and loading state.
func newUIModel(opts UIOptions) uiModel {
	return uiModel{
		client:     opts.Client,
		webURL:     opts.WebURL,
		hyperlinks: opts.Hyperlinks,
		width:      defaultTermWidth,
		loading:    true,
	}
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
		m.height = msg.Height
	case crawlsLoadedMsg:
		if msg.page != m.page {
			return m, nil
		}

		m.loading = false
		m.err = nil

		if msg.err != nil {
			m.err = msg.err
			return m, nil
		}

		m.crawls = msg.crawls
		m.hasNext = msg.hasNext
		m.cursor = max(0, min(m.cursor, len(m.crawls)-1))
	case tea.KeyPressMsg:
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
			if m.page > 0 {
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
		}
	}

	return m, nil
}

// View renders the current UI state into a Bubble Tea view.
func (m uiModel) View() tea.View {
	v := tea.NewView(fmt.Sprintf("(page %d, %d crawls)", m.page+1, len(m.crawls)))
	v.AltScreen = true
	return v
}

// loadPage transitions the model into a loading state for page and returns its fetch command.
func (m uiModel) loadPage(page int) (tea.Model, tea.Cmd) {
	if page != m.page {
		m.page = page
		m.cursor = 0
		m.hasNext = false
	}
	m.err = nil
	m.loading = true

	return m, m.fetchPageCmd(m.page)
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
