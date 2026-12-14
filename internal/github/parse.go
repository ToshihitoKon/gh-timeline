package github

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"
)

// ghostLogin は削除済みアカウントの表示名。GitHub の Web 表示に合わせている。
const ghostLogin = "ghost"

// firstPages は first_pages.graphql の応答の data。
type firstPages struct {
	Viewer struct{ Login string } `json:"viewer"`
	// searches は検索結果を、first_pages.graphql で付けた別名（searchQueries のキー）ごとに持つ。
	// 検索条件ごとのフィールドを並べないのは、名前を書く場所が増え、書き忘れた検索条件の結果を
	// JSON の読み込みが黙って捨てるため。
	searches map[string]*searchConnection
}

func (p *firstPages) UnmarshalJSON(data []byte) error {
	// メソッドを持たない型として読み、この UnmarshalJSON を呼び返さないようにする
	type viewerOnly firstPages
	if err := json.Unmarshal(data, (*viewerOnly)(p)); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &p.searches); err != nil {
		return err
	}
	delete(p.searches, "viewer")
	return nil
}

// namedConnection は検索条件の名前（first_pages.graphql の変数名）と、その検索結果。
type namedConnection struct {
	name string
	conn *searchConnection
}

// connections は names の検索結果を names の順に返す。応答に無い、または null の検索結果は空の結果にする。
func (p *firstPages) connections(names []string) []namedConnection {
	conns := make([]namedConnection, 0, len(names))
	for _, name := range names {
		conn := p.searches[name]
		if conn == nil {
			conn = &searchConnection{}
		}
		conns = append(conns, namedConnection{name, conn})
	}
	return conns
}

// openPullRequestsPage は open_pull_requests.graphql の応答の data。
type openPullRequestsPage struct {
	Viewer struct{ Login string } `json:"viewer"`
	Search *struct {
		IssueCount int                  `json:"issueCount"`
		Nodes      []rawOpenPullRequest `json:"nodes"`
	} `json:"search"`
}

// rawOpenPullRequest は open な PR の一覧の検索結果の 1 件。自分との関係を表す項目は、一覧でだけ取得する。
type rawOpenPullRequest struct {
	rawItem
	Author                    *rawActor         `json:"author"` // 作者のアカウントが削除されていれば null
	ViewerDidAuthor           bool              `json:"viewerDidAuthor"`
	ViewerLatestReviewRequest *rawReviewRequest `json:"viewerLatestReviewRequest"` // 自分へのレビュー依頼が無ければ null
	ViewerLatestReview        *struct {
		State string `json:"state"`
	} `json:"viewerLatestReview"` // 自分のレビューが無ければ null
	Assignees struct {
		Nodes []rawActor `json:"nodes"`
	} `json:"assignees"`
	ReviewRequests struct {
		Nodes []rawReviewRequest `json:"nodes"`
	} `json:"reviewRequests"`
	LatestReviews struct {
		Nodes []rawLatestReview `json:"nodes"`
	} `json:"latestReviews"` // 人ごとに最新の 1 件
}

type rawLatestReview struct {
	State  string    `json:"state"`
	Author *rawActor `json:"author"` // アカウントが削除されていれば null
}

type rawReviewRequest struct {
	RequestedReviewer *rawActor `json:"requestedReviewer"` // User / Team / Bot など。読めなければ null
}

// isToTeam は、r がチームへのレビュー依頼かを返す。
func (r *rawReviewRequest) isToTeam() bool {
	return r != nil && r.RequestedReviewer != nil && r.RequestedReviewer.Typename == "Team"
}

// nextPage は next_page.graphql の応答の data。
type nextPage struct {
	Search searchConnection `json:"search"`
}

type searchConnection struct {
	IssueCount int `json:"issueCount"`
	PageInfo   struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []rawItem `json:"nodes"`
}

type rawActor struct {
	Typename string `json:"__typename"`
	Login    string `json:"login"`
}

func (a *rawActor) isBot() bool {
	return a != nil && a.Typename == "Bot"
}

type rawItem struct {
	Typename    string    `json:"__typename"`
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	State       string    `json:"state"`
	StateReason string    `json:"stateReason"`
	IsDraft     bool      `json:"isDraft"`
	UpdatedAt   time.Time `json:"updatedAt"`
	Repository  struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	TimelineItems struct {
		Nodes []rawEvent `json:"nodes"`
	} `json:"timelineItems"`
	Reviews struct {
		Nodes []rawEvent `json:"nodes"`
	} `json:"reviews"` // PR のみ
	HeadRefName    string `json:"headRefName"` // PR のみ
	HeadRepository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"headRepository"` // PR のみ。fork が削除されると null
}

// key は convertItem で作る Item の Key と同じ値を返す。
func (raw rawItem) key() string {
	return itemKey(stripControl(raw.Repository.NameWithOwner), raw.Number)
}

type rawEvent struct {
	Typename    string     `json:"__typename"`
	ID          string     `json:"id"`
	CreatedAt   time.Time  `json:"createdAt"`
	SubmittedAt *time.Time `json:"submittedAt"`
	State       string     `json:"state"`
	Body        string     `json:"body"`
	Author      *rawActor  `json:"author"`
	Actor       *rawActor  `json:"actor"`
	Comments    *struct {
		TotalCount int                `json:"totalCount"`
		Nodes      []rawReviewComment `json:"nodes"`
	} `json:"comments"`
	Commit *struct {
		OID           string    `json:"oid"`
		CommittedDate time.Time `json:"committedDate"`
		Author        *struct {
			Name string    `json:"name"`
			User *rawActor `json:"user"`
		} `json:"author"`
	} `json:"commit"`
	RequestedReviewer *struct {
		Login string `json:"login"`
		Name  string `json:"name"` // Team の場合
	} `json:"requestedReviewer"`
	Assignee *rawActor `json:"assignee"`
	Source   *rawRef   `json:"source"` // CrossReferencedEvent の参照元
}

type rawRef struct {
	Typename   string `json:"__typename"`
	Number     int    `json:"number"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

type rawReviewComment struct {
	ReplyTo *struct{} `json:"replyTo"`
}

// buildResult は検索結果を、条件をまたいで重複を除いた SearchResult にする。
// partialErrors は、結果の一部を取得できなかったときのメッセージ。
func buildResult(viewer string, conns []namedConnection, partialErrors []string) SearchResult {
	result := SearchResult{Viewer: viewer, PartialErrors: uniqueMessages(partialErrors)}
	seenKeys := map[string]bool{}
	for _, c := range conns {
		if c.conn.IssueCount > MaxSearchHits {
			result.Truncated = true
		}
		for _, raw := range c.conn.Nodes {
			key := raw.key()
			if seenKeys[key] {
				continue
			}
			item, ok := convertItem(raw)
			if !ok {
				continue
			}
			seenKeys[key] = true
			result.Items = append(result.Items, item)
		}
	}
	slices.SortStableFunc(result.Items, func(a, b Item) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return result
}

// uniqueMessages は msgs から重複を除き、最初に現れた順に並べる。
// 権限の無いノードが複数あると、同じメッセージが件数の分だけ返るため。
func uniqueMessages(msgs []string) []string {
	var unique []string
	for _, msg := range msgs {
		if !slices.Contains(unique, msg) {
			unique = append(unique, msg)
		}
	}
	return unique
}

// buildOpenPullRequests は open な PR の検索結果を一覧にする。page.Search は null でないこと。
// page.Viewer は自分の login で、アサインされているかの判断に使う。partialErrors は応答の errors のメッセージ。
func buildOpenPullRequests(page *openPullRequestsPage, includeTeamReviews bool, partialErrors []string) *OpenPullRequests {
	prs := &OpenPullRequests{TotalCount: page.Search.IssueCount, PartialErrors: uniqueMessages(partialErrors)}
	for _, raw := range page.Search.Nodes {
		item, ok := convertItem(raw.rawItem)
		if !ok {
			prs.NumUnreadable++
			continue
		}
		prs.Items = append(prs.Items, OpenPullRequest{
			Item:           item,
			Involvement:    involvementOf(raw, page.Viewer.Login, includeTeamReviews),
			HasHumanReview: hasHumanReview(raw),
		})
	}
	// 検索の sort:updated-desc に任せず並べ直すのは、検索インデックス上の更新日時と
	// 応答の updatedAt が食い違いうるため。食い違うと、行に出す時刻の並びが崩れる。
	slices.SortStableFunc(prs.Items, func(a, b OpenPullRequest) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return prs
}

// involvementOf は、open な PR が一覧に載った理由を、Involvement の定義の順で最初に当てはまるもので返す。
// どれにも当てはまらなければ InvolvementUnknown を返す。
//
// viewerLatestReviewRequest の依頼先の種類まで見るのは、チーム経由の依頼もこの項目に入るかが
// ドキュメントに無く、入る場合に、個人への依頼に絞った既定の設定でも requested と出てしまうため。
// 入らない場合に備えて、チームへの依頼は reviewRequests からも探す。
func involvementOf(raw rawOpenPullRequest, viewer string, includeTeamReviews bool) Involvement {
	isAssigned := slices.ContainsFunc(raw.Assignees.Nodes, func(a rawActor) bool { return a.Login == viewer })
	hasReviewed := raw.ViewerLatestReview != nil && raw.ViewerLatestReview.State != "PENDING"
	hasTeamRequest := raw.ViewerLatestReviewRequest.isToTeam() ||
		slices.ContainsFunc(raw.ReviewRequests.Nodes, func(r rawReviewRequest) bool { return r.isToTeam() })
	switch {
	case raw.ViewerDidAuthor:
		return InvolvementAuthor
	case raw.ViewerLatestReviewRequest != nil && !raw.ViewerLatestReviewRequest.isToTeam():
		return InvolvementReviewRequested
	case isAssigned:
		return InvolvementAssigned
	case hasReviewed:
		return InvolvementReviewed
	case includeTeamReviews && hasTeamRequest:
		return InvolvementTeamReviewRequested
	}
	return InvolvementUnknown
}

// hasHumanReview は、PR の作者以外の人が、提出したレビューを 1 件でも持っているかを返す。
//
// 作者のレビューを除くのは、作者が自分の PR の差分にコメントするとレビューとして記録され、
// 誰も見ていないのにレビュー済みになってしまうため。bot を除くのは、bot が自動でレビューする
// リポジトリで、チームへの依頼がすべてレビュー済みになってしまうため。
func hasHumanReview(raw rawOpenPullRequest) bool {
	return slices.ContainsFunc(raw.LatestReviews.Nodes, func(r rawLatestReview) bool {
		isByAuthor := r.Author != nil && raw.Author != nil && r.Author.Login == raw.Author.Login
		return r.State != "PENDING" && !r.Author.isBot() && !isByAuthor
	})
}

// convertItem は検索結果の 1 件を Item にする。PR / issue 以外
// （権限不足で中身が空のノードなど）は ok=false を返す。
func convertItem(raw rawItem) (Item, bool) {
	var kind Kind
	switch raw.Typename {
	case "PullRequest":
		kind = KindPullRequest
	case "Issue":
		kind = KindIssue
	default:
		return Item{}, false
	}

	item := Item{
		Kind:        kind,
		Repo:        stripControl(raw.Repository.NameWithOwner),
		Number:      raw.Number,
		Title:       stripControl(raw.Title),
		URL:         raw.URL,
		State:       raw.State,
		StateReason: raw.StateReason,
		IsDraft:     raw.IsDraft,
		UpdatedAt:   raw.UpdatedAt,
		headRef:     raw.HeadRefName,
	}
	if raw.HeadRepository != nil {
		item.headRepo = raw.HeadRepository.NameWithOwner
	}
	for _, re := range slices.Concat(raw.TimelineItems.Nodes, raw.Reviews.Nodes) {
		if ev, ok := convertEvent(re); ok {
			ev.Actor, ev.Target = stripControl(ev.Actor), stripControl(ev.Target)
			item.Events = append(item.Events, ev)
		}
	}
	sortByTime(item.Events)
	item.Events = dropClosedByMerge(item.Events)
	return item, true
}

// sortByTime はイベントを古い順に並べる。同じ時刻のイベントは元の並びを保つ。
func sortByTime(events []Event) {
	slices.SortStableFunc(events, func(a, b Event) int { return a.At.Compare(b.At) })
}

// closedByMergeWindow は、MergedEvent からこの時間内に記録された ClosedEvent をマージに伴うものとみなす幅。
// GitHub は ClosedEvent を MergedEvent の 1 秒後に記録することがある。
// 時刻は秒単位のため、観測した 1 秒の差に余裕を持たせて 5 秒にした。
// マージ済みの PR は開き直せず、マージより後に別の close は起きないため、幅を広げても残すべき closed を消すことはない。
const closedByMergeWindow = 5 * time.Second

// dropClosedByMerge は、マージ時に GitHub が MergedEvent と同時か直後に記録する ClosedEvent を除く。
// "closed" まで出すと、マージとは別に閉じられたように読めるため。
// 並び順で「merged の直後の closed」を探さず時刻で照らし合わせるのは、同時刻の 2 件の順序が決まっていないため。
// マージ済みの PR の closed をすべて除かないのは、マージ前に閉じて開き直した回の closed を残すため。
func dropClosedByMerge(events []Event) []Event {
	var mergedAts []time.Time
	for _, ev := range events {
		if ev.Type == EventMerged {
			mergedAts = append(mergedAts, ev.At)
		}
	}
	return slices.DeleteFunc(events, func(ev Event) bool {
		return ev.Type == EventClosed && slices.ContainsFunc(mergedAts, func(mergedAt time.Time) bool {
			sinceMerge := ev.At.Sub(mergedAt)
			return sinceMerge >= 0 && sinceMerge <= closedByMergeWindow
		})
	})
}

// actorEventTypes は、行った人と時刻のほかに読む項目が無い GraphQL のイベント型と、その EventType。
var actorEventTypes = map[string]EventType{
	"MergedEvent":             EventMerged,
	"ClosedEvent":             EventClosed,
	"ReopenedEvent":           EventReopened,
	"ReadyForReviewEvent":     EventReadyForReview,
	"ConvertToDraftEvent":     EventConvertedToDraft,
	"HeadRefForcePushedEvent": EventForcePushed,
}

func convertEvent(raw rawEvent) (Event, bool) {
	if t, ok := actorEventTypes[raw.Typename]; ok {
		return actorEvent(t, raw), true
	}
	switch raw.Typename {
	case "IssueComment":
		return Event{ID: raw.ID, Type: EventCommented, Actor: loginOrGhost(raw.Author), IsActorBot: raw.Author.isBot(), At: raw.CreatedAt}, true
	case "PullRequestReview":
		// 提出前（PENDING）のレビューは submittedAt が null。
		// 他人の PENDING は API から見えず、自分の下書きを「更新」として出す意味もない。
		if raw.SubmittedAt == nil {
			return Event{}, false
		}
		return Event{ID: raw.ID, Type: reviewEventType(raw), Actor: loginOrGhost(raw.Author), IsActorBot: raw.Author.isBot(), At: *raw.SubmittedAt}, true
	case "PullRequestCommit":
		if raw.Commit == nil {
			return Event{}, false
		}
		actor := commitActor(raw)
		return Event{ID: raw.Commit.OID, Type: EventCommitted, Actor: actor, IsActorBot: isBotCommitAuthor(actor), At: raw.Commit.CommittedDate}, true
	case "ReviewRequestedEvent":
		ev := actorEvent(EventReviewRequested, raw)
		if r := raw.RequestedReviewer; r != nil {
			ev.Target = cmp.Or(r.Login, r.Name)
		}
		return ev, true
	case "AssignedEvent":
		ev := actorEvent(EventAssigned, raw)
		if raw.Assignee != nil {
			ev.Target = raw.Assignee.Login
		}
		return ev, true
	case "CrossReferencedEvent":
		ev := actorEvent(EventReferenced, raw)
		ev.Source = convertRef(raw.Source)
		return ev, true
	}
	return Event{}, false
}

// convertRef は参照元を Ref にする。PR / issue 以外（権限不足で中身が空のノードなど）は nil を返す。
func convertRef(raw *rawRef) *Ref {
	if raw == nil {
		return nil
	}
	ref := &Ref{Repo: stripControl(raw.Repository.NameWithOwner), Number: raw.Number}
	switch raw.Typename {
	case "PullRequest":
		ref.Kind = KindPullRequest
	case "Issue":
		ref.Kind = KindIssue
	default:
		return nil
	}
	return ref
}

func reviewEventType(raw rawEvent) EventType {
	switch raw.State {
	case "APPROVED":
		return EventApproved
	case "CHANGES_REQUESTED":
		return EventChangesRequested
	}
	if isReplyOnly(raw) {
		return EventReplied
	}
	return EventReviewed
}

// isReplyOnly は、本文が無く、コメントがすべて既存スレッドへの返信のレビューかを返す。
// 新しいスレッドや本文を含むレビューは GitHub の画面でもレビューとして出るため、返信として扱わない。
func isReplyOnly(raw rawEvent) bool {
	c := raw.Comments
	if raw.Body != "" || c == nil || c.TotalCount == 0 || c.TotalCount > len(c.Nodes) {
		return false
	}
	return !slices.ContainsFunc(c.Nodes, func(n rawReviewComment) bool { return n.ReplyTo == nil })
}

func actorEvent(t EventType, raw rawEvent) Event {
	return Event{ID: raw.ID, Type: t, Actor: loginOrGhost(raw.Actor), IsActorBot: raw.Actor.isBot(), At: raw.CreatedAt}
}

// isBotCommitAuthor はコミットの行った人が bot かを返す。
// __typename で見分けないのは、コミットの author.user が User 型に限られ、bot のコミットでは null になって
// git の author 名（dependabot[bot] など）が残るため。author 名は自由に付けられるが、[bot] で終わる人はまずいない。
func isBotCommitAuthor(actor string) bool {
	return strings.HasSuffix(actor, "[bot]")
}

// commitActor は GitHub ユーザーに紐づかないコミット（メールアドレスが未登録など）でも
// 誰のコミットか分かるよう、login が無ければ git の author 名を使う。
func commitActor(raw rawEvent) string {
	a := raw.Commit.Author
	if a == nil {
		return ghostLogin
	}
	return cmp.Or(loginOf(a.User), a.Name, ghostLogin)
}

func loginOrGhost(a *rawActor) string {
	return cmp.Or(loginOf(a), ghostLogin)
}

// loginOf は a の login を返す。a が nil なら空文字列。
func loginOf(a *rawActor) string {
	if a == nil {
		return ""
	}
	return a.Login
}

// stripControl は C0 / C1 制御文字と DEL を除く。描画側ではなく取り込む段階で除くのは、
// TUI と -dump の出力先ごとに除き漏れが出ないようにするため。
// タブと改行は除かずに半角スペースへ置き換える。除くと前後の語がつながってしまう。
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}
