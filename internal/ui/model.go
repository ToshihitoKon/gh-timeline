// Package ui は bubbletea を使った TUI 表示と、-dump と共通の更新の描画を提供する。
package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/ToshihitoKon/gh-timeline/internal/github"
	"github.com/ToshihitoKon/gh-timeline/internal/timeline"
)

// spinnerFrameInterval はスピナーの 1 フレームあたりの時間（cc-dashboard と同じ 3fps）。
const spinnerFrameInterval = time.Second / 3

// chromeLines は viewport 以外に使う行数（タイトルと状態の行・タブの行・フッタ）。
const chromeLines = 3

// tab は表示中のタブ。
type tab int

const (
	tabTimeline tab = iota
	tabOpenPullRequests
)

type pollTickMsg struct{ seq int }

type fetchedMsg struct {
	poll   timeline.Poll
	result github.SearchResult
	err    error
}

// Model は TUI 全体の状態。
type Model struct {
	fetcher  timeline.Fetcher
	tracker  *timeline.Tracker
	interval time.Duration
	showURL  bool

	viewer  string
	batches []timeline.Batch
	// lastCheckedAt は直近に成功した取得の開始時刻で、ゼロなら取得に一度も成功していない。
	lastCheckedAt time.Time
	nextPollAt    time.Time
	lastErr       error
	// missingResultsWarning と truncatedWarning は直近に成功した取得の警告で、無ければ空文字列。
	missingResultsWarning string
	truncatedWarning      string
	isFetching            bool

	// readBatchCount は batches の古い側から何件を既読にしたか。既読にする操作は
	// 「表示中の最新まで」の一種類だけなので、Batch ごとに既読かどうかを持たずに済む。
	readBatchCount int

	renderCache batchRenderCache

	// openPullRequests は直近に取得できた open な PR の一覧で、一度も取得できていなければ nil。
	// 取得に失敗した回や、一覧の検索だけが null で返った回は前回のものを残す。
	openPullRequests *github.OpenPullRequests
	// openPullRequestsCheckedAt は openPullRequests を取得したポーリングの開始時刻。行の時刻に日付を付けるかの判定に使う。
	openPullRequestsCheckedAt time.Time

	activeTab tab

	// pollSeq は予約中のポーリングを識別する番号。予約し直すと、それ以前に予約した tick を無効にする。
	// r キーで取得するときに番号を進めないのは、取得中に届いた tick は isFetching で、
	// 取得後に届いた tick は取得後の予約し直しで捨てられるため。
	pollSeq int

	// viewport をタブごとに持つ。1 つの viewport でタブごとのスクロール位置だけを覚えないのは、
	// 一覧を表示している間にタイムラインの先頭へ Batch が足されると、覚えた位置がずれるため。
	timelineView         viewport.Model
	openPullRequestsView viewport.Model
	spinner              spinner.Model
	ready                bool // 最初の WindowSizeMsg を受け取るまで viewport は使えない
}

// NewModel は Model を作る。showURL が true なら PR / issue の見出し行の次に URL の行を出す。
func NewModel(fetcher timeline.Fetcher, tracker *timeline.Tracker, interval time.Duration, showURL bool) Model {
	sp := spinner.New(spinner.WithSpinner(spinner.Spinner{Frames: spinner.Dot.Frames, FPS: spinnerFrameInterval}))
	return Model{fetcher: fetcher, tracker: tracker, interval: interval, showURL: showURL, spinner: sp}
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(func() tea.Msg { return pollTickMsg{seq: 0} }, m.spinner.Tick)
}

// startFetch は検索を開始する。検索範囲は tracker から開始時点で決め、
// Apply まで含めて tracker を触るのは Update（メインの goroutine）の中だけにする。
func (m *Model) startFetch(now time.Time) tea.Cmd {
	m.isFetching = true
	poll := m.tracker.StartPoll(now)
	fetcher := m.fetcher
	return func() tea.Msg {
		result, err := poll.Fetch(fetcher, timeline.FetchTimeout)
		return fetchedMsg{poll: poll, result: result, err: err}
	}
}

// scheduleNextPoll は次のポーリングを予約する。固定周期の tick ではなく、
// 直前の取得が終わってから次を予約する自己クロック方式にして、
// 取得が長引いてもポーリングが積み上がらないようにしている。
func (m *Model) scheduleNextPoll(now time.Time) tea.Cmd {
	m.pollSeq++
	seq := m.pollSeq
	m.nextPollAt = now.Add(m.interval)
	return tea.Tick(m.interval, func(time.Time) tea.Msg { return pollTickMsg{seq: seq} })
}

// Update の中では、m を書き換えるメソッド（startFetch、scheduleNextPoll）を
// return m, m.startFetch(...) のように m と同じ文で呼ばない。
// 戻り値の m を読むのがメソッド呼び出しの前か後かは Go の仕様で決まっていない。
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		height := max(msg.Height-chromeLines, 1)
		if !m.ready {
			m.timelineView = viewport.New(msg.Width, height)
			m.openPullRequestsView = viewport.New(msg.Width, height)
			m.ready = true
		} else {
			for _, v := range []*viewport.Model{&m.timelineView, &m.openPullRequestsView} {
				v.Width = msg.Width
				v.Height = height
			}
		}
		m.refreshTimeline()
		m.refreshOpenPullRequests()
		return m, nil

	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "r":
			if m.isFetching {
				return m, nil
			}
			cmd := m.startFetch(time.Now())
			return m, cmd
		case "t":
			if m.activeTab == tabTimeline {
				m.activeTab = tabOpenPullRequests
			} else {
				m.activeTab = tabTimeline
			}
			return m, nil
		case " ":
			// viewport の既定ではスペースが 1 画面下へのスクロールに割り当たっているため、
			// 一覧のタブでも viewport に渡さずここで止める。
			if m.activeTab == tabTimeline {
				m.readBatchCount = len(m.batches)
				m.refreshTimeline()
			}
			return m, nil
		case "G", "end":
			m.activeView().GotoBottom()
			return m, nil
		case "g", "home":
			m.activeView().GotoTop()
			return m, nil
		}
		v := m.activeView()
		var cmd tea.Cmd
		*v, cmd = v.Update(msg)
		return m, cmd

	case pollTickMsg:
		if msg.seq != m.pollSeq || m.isFetching {
			return m, nil
		}
		cmd := m.startFetch(time.Now())
		return m, cmd

	case fetchedMsg:
		m.isFetching = false
		m.lastErr = msg.err
		if msg.err == nil {
			isFirstFetch := m.lastCheckedAt.IsZero()
			m.lastCheckedAt = msg.poll.StartedAt
			m.viewer = msg.result.Viewer
			m.missingResultsWarning = timeline.MissingResultsWarning(msg.result)
			m.truncatedWarning = timeline.TruncatedWarning(msg.result)
			// 部分的な結果でも検索範囲を進める。SAML SSO のように毎回同じ PR / issue が取れない場合、
			// 範囲を止めると広がり続け、やがて検索の上限件数に達するため。
			batch := m.tracker.Apply(msg.poll, msg.result.Items)
			hasUpdates := len(batch.Entries) > 0
			if hasUpdates {
				m.batches = append(m.batches, batch)
			}
			if isFirstFetch {
				m.readBatchCount = len(m.batches)
			}
			// 初回の取得では更新が無くても「Loading...」を「No updates since ...」に
			// 置き換える必要があるため描き直す。
			if isFirstFetch || hasUpdates {
				m.refreshTimeline()
			}
			if prs := msg.result.OpenPullRequests; prs != nil {
				m.openPullRequests = prs
				m.openPullRequestsCheckedAt = msg.poll.StartedAt
			}
			// 一覧を取れなかった回も描き直すのは、初回の「Loading...」を取得できなかった旨に置き換えるため
			m.refreshOpenPullRequests()
		}
		cmd := m.scheduleNextPoll(time.Now())
		return m, cmd

	case spinner.TickMsg:
		// スピナーは状態行（View で毎回組み立てる）にしか出さないため、
		// viewport の内容を作り直す必要はない。tick のチェーンは取得中かどうかに
		// かかわらず継続させ、再起動の経路を持たずに済むようにしている。
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	}
	return m, nil
}

// activeView は表示中のタブの viewport を返す。
func (m *Model) activeView() *viewport.Model {
	if m.activeTab == tabOpenPullRequests {
		return &m.openPullRequestsView
	}
	return &m.timelineView
}

// refreshTimeline はタイムラインの viewport の内容を作り直す。先頭を表示していた場合は
// 追記後も先頭に追従させる。過去の分を読んでいる最中は、先頭に足された行数だけ
// オフセットをずらし、読んでいた行が画面上で動かないようにする。
//
// 行数の差をそのまま先頭への追加分とみなせるのは、追記が先頭にしか起きず、
// 端末幅の変更では行を折り返さず切り詰めるため行数が変わらないから。
func (m *Model) refreshTimeline() {
	if !m.ready {
		return
	}
	wasAtTop := m.timelineView.AtTop()
	prevLines := m.timelineView.TotalLineCount()
	prevOffset := m.timelineView.YOffset
	m.timelineView.SetContent(m.renderTimeline())
	if wasAtTop {
		m.timelineView.GotoTop()
		return
	}
	m.timelineView.SetYOffset(prevOffset + m.timelineView.TotalLineCount() - prevLines)
}

// refreshOpenPullRequests は一覧の viewport の内容を作り直す。一覧は取得のたびに丸ごと入れ替わり、
// タイムラインのように読んでいた行を追えないため、スクロール位置はそのまま残す。
func (m *Model) refreshOpenPullRequests() {
	if !m.ready {
		return
	}
	m.openPullRequestsView.SetContent(m.renderOpenPullRequests())
}

func (m *Model) renderOpenPullRequests() string {
	switch {
	case m.openPullRequests != nil:
		return RenderOpenPullRequests(*m.openPullRequests, m.openPullRequestsCheckedAt, RenderOptions{
			Viewer:  m.viewer,
			Width:   m.openPullRequestsView.Width,
			ShowURL: m.showURL,
			IsTUI:   true,
		})
	case m.lastCheckedAt.IsZero():
		return faintStyle.Render("Loading...")
	}
	return faintStyle.Render("Open pull requests unavailable.")
}

func (m *Model) renderTimeline() string {
	if len(m.batches) == 0 {
		if m.lastCheckedAt.IsZero() {
			return faintStyle.Render("Loading...")
		}
		// 初めて成功した取得は、失敗した回があっても初回の始点から検索している
		return faintStyle.Render(NoUpdatesText(m.tracker.FirstSince()))
	}
	return m.renderCache.render(m.batches, m.readBatchCount, RenderOptions{
		Viewer:  m.viewer,
		Width:   m.timelineView.Width,
		ShowURL: m.showURL,
		IsTUI:   true,
	})
}

func (m Model) View() string {
	if !m.ready {
		return "starting...\n"
	}
	viewer := "..."
	if m.viewer != "" {
		viewer = "@" + m.viewer
	}
	title := lipgloss.NewStyle().Bold(true).Render("gh-timeline — " + viewer)
	// 折り返しで viewport の高さの計算がずれないよう、viewport 以外の行も端末幅で切り詰める。
	width := m.timelineView.Width
	return titleLine(title, m.statusLine(), width) + "\n" + truncate(m.tabLine(), width) + "\n" + m.activeView().View() + "\n" + truncate(m.footer(), width)
}

// titleStatusMinGap は、端末が狭く右寄せできないときに、タイトルと状態の間に空ける桁数。
// 1 桁ではタイトルの末尾のログイン名と状態がつながって読めるため 2 桁にする。
const titleStatusMinGap = 2

// titleLine はタイトルを左に、状態を右端に寄せた 1 行を返す。幅が足りなければタイトルを残し、状態の側を切り詰める。
func titleLine(title, status string, width int) string {
	if status == "" {
		return truncate(title, width)
	}
	gap := max(width-ansi.StringWidth(title)-ansi.StringWidth(status), titleStatusMinGap)
	return truncate(title+strings.Repeat(" ", gap)+status, width)
}

// activeTabStyle は表示中のタブ名の描き方。[ ] で囲むなど文字で示さないのは、タブの並びだと読み取れなかったため。
var activeTabStyle = lipgloss.NewStyle().Reverse(true)

// tabLine はタブ名を並べ、表示中のタブを反転表示にし、もう片方を薄くする。
// 一覧のタブ名には、切り替える前に抱えている PR の数が分かるよう、取得できていれば件数を付ける。
func (m Model) tabLine() string {
	openPullRequestsName := "open PRs"
	if m.openPullRequests != nil {
		openPullRequestsName = fmt.Sprintf("open PRs (%d)", m.openPullRequests.TotalCount)
	}
	tabs := []struct {
		tab  tab
		name string
	}{{tabTimeline, "timeline"}, {tabOpenPullRequests, openPullRequestsName}}
	parts := make([]string, len(tabs))
	for i, t := range tabs {
		label := " " + t.name + " "
		if t.tab == m.activeTab {
			parts[i] = activeTabStyle.Render(label)
		} else {
			parts[i] = faintStyle.Render(label)
		}
	}
	return strings.Join(parts, faintStyle.Render("│"))
}

func (m Model) statusLine() string {
	if m.isFetching {
		// spinner.Dot のフレームは後ろに空白を含む
		return m.spinner.View() + faintStyle.Render("checking...")
	}
	if m.nextPollAt.IsZero() {
		return ""
	}
	text := fmt.Sprintf("next %s · every %s", m.nextPollAt.Format(clockLayout), m.interval)
	// checked には成功した回の時刻だけを出す。失敗した回の時刻を出すと、取得できたように読めるため。
	if !m.lastCheckedAt.IsZero() {
		text = fmt.Sprintf("checked %s · %s", m.lastCheckedAt.Format(clockLayout), text)
	}
	return faintStyle.Render(text)
}

func (m Model) footer() string {
	// 区切りを空白 2 つにしているのは、3 つでは t: switch を足したタイムラインのタブで 83 桁になり、
	// 80 桁の端末で末尾の q: quit が切れるため。
	keys := faintStyle.Render("↑/↓: scroll  g/G: top/bottom  space: mark read  t: switch  r: refresh  q: quit")
	if m.activeTab == tabOpenPullRequests {
		keys = faintStyle.Render("↑/↓: scroll  g/G: top/bottom  t: switch  r: refresh  q: quit")
	}
	// エラーと警告はキー案内より前に出す。後ろに付けると、80 桁の端末ではキー案内だけで
	// 幅をほぼ使い切り、切り詰めで本文が消えてしまうため。
	switch {
	case m.lastErr != nil:
		// 失敗した回は tracker の検索範囲を進めないので、次の成功時にまとめて取り直される。
		return closedStyle.Render("error: "+oneLine(m.lastErr.Error())) + "   " + keys
	case m.missingResultsWarning != "":
		return draftStyle.Render(oneLine(m.missingResultsWarning)) + "   " + keys
	case m.truncatedWarning != "":
		return draftStyle.Render(m.truncatedWarning) + "   " + keys
	}
	return keys
}

// oneLine は、複数行になりうるメッセージ（GitHub API の HTTP エラーなど）をフッタの 1 行に収める。
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
