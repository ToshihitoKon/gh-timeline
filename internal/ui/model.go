// Package ui は bubbletea を使った TUI 表示と、-dump と共通の更新の描画を提供する。
package ui

import (
	"context"
	"errors"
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

type openPullRequestsFetchedMsg struct {
	startedAt time.Time
	prs       *github.OpenPullRequests
	err       error
}

// Fetcher はタイムラインと open な PR の一覧を取得する。テストで差し替える。
type Fetcher interface {
	timeline.Fetcher
	OpenPullRequests(ctx context.Context) (*github.OpenPullRequests, error)
}

// openPullRequestsState は open な PR の一覧のタブの状態。
type openPullRequestsState struct {
	// prs は直近に取得できた一覧で、一度も取得できていなければ nil。取得に失敗した回は前回のものを残す。
	prs       *github.OpenPullRequests
	checkedAt time.Time // prs を取得した回の開始時刻
	// lastTriedAt は直近の取得の開始時刻で、lastErr はその回のエラー（成功していれば nil）。
	lastTriedAt time.Time
	lastErr     error
	isFetching  bool
	// isStale は、裏のタブにある間に端末の幅が変わり、表示する前に描き直す必要があることを示す。
	isStale bool
}

// Model は TUI 全体の状態。
type Model struct {
	fetcher  Fetcher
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

	openPullRequests openPullRequestsState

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
func NewModel(fetcher Fetcher, tracker *timeline.Tracker, interval time.Duration, showURL bool) Model {
	sp := spinner.New(spinner.WithSpinner(spinner.Spinner{Frames: spinner.Dot.Frames, FPS: spinnerFrameInterval}))
	return Model{fetcher: fetcher, tracker: tracker, interval: interval, showURL: showURL, spinner: sp}
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(func() tea.Msg { return pollTickMsg{seq: 0} }, m.spinner.Tick)
}

// startFetch はタイムラインの検索と open な PR の一覧の取得を開始する。検索範囲は tracker から開始時点で決め、
// Apply まで含めて tracker を触るのは Update（メインの goroutine）の中だけにする。
//
// 2 つを 1 つの Cmd で待ち合わせないのは、一覧の取得が遅いときや失敗したときに、タイムラインまで待たせないため。
func (m *Model) startFetch(now time.Time) tea.Cmd {
	m.isFetching = true
	poll := m.tracker.StartPoll(now)
	fetcher := m.fetcher
	fetchTimeline := func() tea.Msg {
		result, err := poll.Fetch(fetcher, timeline.FetchTimeout)
		return fetchedMsg{poll: poll, result: result, err: err}
	}
	return tea.Batch(fetchTimeline, m.startOpenPullRequestsFetch(now))
}

// startOpenPullRequestsFetch は一覧の取得を開始する。取得しないときは nil を返す。
//
// 前回の取得がまだ終わっていなければ重ねない。r キーでの取得は、タイムラインの取得が終われば
// 一覧の取得中にも始められるため。GitHub が一覧の検索を受け付けないと分かった後は、取り直しても
// 変わらないため取りに行かない。
func (m *Model) startOpenPullRequestsFetch(now time.Time) tea.Cmd {
	if m.openPullRequests.isFetching || errors.Is(m.openPullRequests.lastErr, github.ErrOpenPullRequestsUnsupported) {
		return nil
	}
	m.openPullRequests.isFetching = true
	fetcher := m.fetcher
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeline.FetchTimeout)
		defer cancel()
		prs, err := fetcher.OpenPullRequests(ctx)
		return openPullRequestsFetchedMsg{startedAt: now, prs: prs, err: err}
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
		// 裏にある一覧は表示するときに描く。一覧には、タイムラインのような幅によらない描画のキャッシュが無く、
		// ドラッグでのリサイズのように続けて届くと、見ていない一覧を毎回丸ごと描き直すことになるため。
		if m.activeTab == tabOpenPullRequests {
			m.refreshOpenPullRequests()
		} else {
			m.openPullRequests.isStale = true
		}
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
		case "tab":
			if m.activeTab == tabOpenPullRequests {
				m.activeTab = tabTimeline
				return m, nil
			}
			m.activeTab = tabOpenPullRequests
			if m.openPullRequests.isStale {
				m.refreshOpenPullRequests()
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
		}
		cmd := m.scheduleNextPoll(time.Now())
		return m, cmd

	case openPullRequestsFetchedMsg:
		s := &m.openPullRequests
		s.isFetching = false
		s.lastTriedAt = msg.startedAt
		s.lastErr = msg.err
		if msg.err == nil {
			s.prs = msg.prs
			s.checkedAt = msg.startedAt
		}
		// 取得できなかった回も描き直すのは、取得できなかった旨と、新しい基準での時刻の書き方を出すため
		m.refreshOpenPullRequests()
		return m, nil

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
	m.openPullRequestsView.SetContent(m.openPullRequestsContent())
	m.openPullRequests.isStale = false
}

// loadingText は、最初の取得が終わるまで各タブに出す文言。
var loadingText = faintStyle.Render("Loading...")

func (m *Model) openPullRequestsContent() string {
	s := m.openPullRequests
	switch {
	case s.prs != nil:
		return renderOpenPullRequests(openPullRequestList{
			prs:       *s.prs,
			checkedAt: s.checkedAt,
			now:       s.lastTriedAt,
			updateErr: s.lastErr,
		}, m.renderOptions(m.openPullRequestsView.Width))
	case errors.Is(s.lastErr, github.ErrOpenPullRequestsUnsupported):
		return faintStyle.Render("This GitHub host cannot search open pull requests.")
	case s.lastErr != nil:
		return faintStyle.Render("Open pull requests unavailable: " + oneLine(s.lastErr.Error()))
	}
	return loadingText
}

func (m *Model) renderTimeline() string {
	if len(m.batches) == 0 {
		if m.lastCheckedAt.IsZero() {
			return loadingText
		}
		// 初めて成功した取得は、失敗した回があっても初回の始点から検索している
		return faintStyle.Render(NoUpdatesText(m.tracker.FirstSince()))
	}
	return m.renderCache.render(m.batches, m.readBatchCount, m.renderOptions(m.timelineView.Width))
}

// renderOptions は、TUI のタブを width 桁で描くときの RenderOptions を返す。
func (m *Model) renderOptions(width int) RenderOptions {
	return RenderOptions{Viewer: m.viewer, Width: width, ShowURL: m.showURL, IsTUI: true}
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
	status := m.statusLine()
	if ansi.StringWidth(title)+titleStatusMinGap+ansi.StringWidth(status) > width {
		status = m.shortStatusLine()
	}
	return titleLine(title, status, width) + "\n" + truncate(m.tabLine(), width) + "\n" + m.activeView().View() + "\n" + truncate(m.footer(), width)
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
	if prs := m.openPullRequests.prs; prs != nil {
		openPullRequestsName = fmt.Sprintf("open PRs (%d)", prs.TotalCount)
	}
	renderTab := func(name string, isActive bool) string {
		if isActive {
			return activeTabStyle.Render(" " + name + " ")
		}
		return faintStyle.Render(" " + name + " ")
	}
	return renderTab("timeline", m.activeTab == tabTimeline) +
		faintStyle.Render("│") +
		renderTab(openPullRequestsName, m.activeTab == tabOpenPullRequests)
}

func (m Model) statusLine() string {
	if m.isFetching || m.nextPollAt.IsZero() {
		return m.shortStatusLine()
	}
	return m.shortStatusLine() + faintStyle.Render(" · every "+m.interval.String())
}

// shortStatusLine は statusLine から間隔を除いたもの。タイトルが長く 1 行に収まらないときに使う。
// 間隔から落とすのは、起動してから変わらない値で、次の取得の時刻より知る必要が薄いため。
func (m Model) shortStatusLine() string {
	if m.isFetching {
		// spinner.Dot のフレームは後ろに空白を含む
		return m.spinner.View() + faintStyle.Render("checking...")
	}
	if m.nextPollAt.IsZero() {
		return ""
	}
	text := "next " + m.nextPollAt.Format(clockLayout)
	// checked には成功した回の時刻だけを出す。失敗した回の時刻を出すと、取得できたように読めるため。
	if !m.lastCheckedAt.IsZero() {
		text = fmt.Sprintf("checked %s · %s", m.lastCheckedAt.Format(clockLayout), text)
	}
	return faintStyle.Render(text)
}

// footerSeparator はフッタの項目の間の空白。3 つでは tab: switch を足したタイムラインのタブで 85 桁になり、
// 80 桁の端末で末尾の q: quit が切れるため 2 つにする。
const footerSeparator = "  "

func (m Model) footer() string {
	keyHints := []string{"↑/↓: scroll", "g/G: top/bottom"}
	if m.activeTab == tabTimeline {
		keyHints = append(keyHints, "space: mark read")
	}
	keyHints = append(keyHints, "tab: switch", "r: refresh", "q: quit")
	keys := faintStyle.Render(strings.Join(keyHints, footerSeparator))
	// エラーと警告はキー案内より前に出す。後ろに付けると、80 桁の端末ではキー案内だけで
	// 幅をほぼ使い切り、切り詰めで本文が消えてしまうため。
	switch {
	case m.lastErr != nil:
		// 失敗した回は tracker の検索範囲を進めないので、次の成功時にまとめて取り直される。
		return closedStyle.Render("error: "+oneLine(m.lastErr.Error())) + footerSeparator + keys
	case m.missingResultsWarning != "":
		return draftStyle.Render(oneLine(m.missingResultsWarning)) + footerSeparator + keys
	case m.truncatedWarning != "":
		return draftStyle.Render(m.truncatedWarning) + footerSeparator + keys
	}
	return keys
}

// oneLine は、複数行になりうるメッセージ（GitHub API の HTTP エラーなど）をフッタの 1 行に収める。
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
