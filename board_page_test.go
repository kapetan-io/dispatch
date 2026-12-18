package dispatch_test

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/grafana/sobek"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The board page (skills/manage/board/index.html) draws what boardView in board.js
// returns. These tests run board.js under sobek, as the page loads it, and call
// boardView with the records the manager stores. They prove the page's logic, not
// the page in a browser.

type boardView struct {
	Header struct {
		Open    int    `json:"open"`
		Updated string `json:"updated"`
		Trouble string `json:"trouble"`
	} `json:"header"`
	Lanes []struct {
		Name  string      `json:"name"`
		Cards []boardCard `json:"cards"`
	} `json:"lanes"`
	Activity []boardActivity `json:"activity"`
}

type boardPR struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

type boardCard struct {
	ID             string   `json:"id"`
	Kind           string   `json:"kind"`
	KindLabel      string   `json:"kindLabel"`
	Urgency        string   `json:"urgency"`
	Head           string   `json:"head"`
	Title          string   `json:"title"`
	Body           string   `json:"body"`
	Recommendation string   `json:"recommendation"`
	Emoji          string   `json:"emoji"`
	Ticket         string   `json:"ticket"`
	TicketURL      string   `json:"ticketUrl"`
	PR             *boardPR `json:"pr"`
	Age            string   `json:"age"`
}

type boardActivity struct {
	ID        string   `json:"id"`
	Head      string   `json:"head"`
	Text      string   `json:"text"`
	Emoji     string   `json:"emoji"`
	Ticket    string   `json:"ticket"`
	TicketURL string   `json:"ticketUrl"`
	PR        *boardPR `json:"pr"`
	Age       string   `json:"age"`
	Decision  *struct {
		Text string `json:"text"`
		URL  string `json:"url"`
		Age  string `json:"age"`
	} `json:"decision"`
}

var boardNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

// drawBoard runs boardView over records, given as the JSON the page builds from the database.
func drawBoard(t *testing.T, records string) boardView {
	t.Helper()
	src, err := os.ReadFile("skills/manage/board/board.js")
	require.NoError(t, err)
	vm := sobek.New()
	_, err = vm.RunScript("board.js", string(src))
	require.NoError(t, err)
	fn, ok := sobek.AssertFunction(vm.Get("boardView"))
	require.True(t, ok)
	parsed, err := vm.RunString("(" + records + ")")
	require.NoError(t, err)
	out, err := fn(sobek.Undefined(), parsed, vm.ToValue(boardNow.UnixMilli()))
	require.NoError(t, err)
	b, err := json.Marshal(out.Export())
	require.NoError(t, err)
	var v boardView
	require.NoError(t, json.Unmarshal(b, &v))
	return v
}

func ago(d time.Duration) string { return boardNow.Add(-d).Format(time.RFC3339) }

func card(id, kind, urgency, since string) string {
	b, _ := json.Marshal(map[string]any{"id": id, "data": map[string]any{
		"kind": kind, "urgency": urgency, "title": id, "since": since,
		"ticket": "ENG-1", "ticketUrl": "https://linear.app/x/issue/ENG-1",
	}})
	return string(b)
}

func laneIDs(v boardView) map[string][]string {
	out := map[string][]string{}
	for _, l := range v.Lanes {
		out[l.Name] = []string{}
		for _, c := range l.Cards {
			out[l.Name] = append(out[l.Name], c.ID)
		}
	}
	return out
}

func TestBoardPutsEachKindInItsLane(t *testing.T) {
	v := drawBoard(t, `{cards: [`+
		card("sec", "security", "Normal", ago(time.Hour))+`,`+
		card("appr", "approval", "Normal", ago(time.Hour))+`,`+
		card("q", "input", "Normal", ago(time.Hour))+`,`+
		card("rec", "recommendation", "Normal", ago(time.Hour))+`,`+
		card("pr", "review", "Normal", ago(time.Hour))+`]}`)

	assert.Equal(t, map[string][]string{
		"Answer": {"sec", "appr", "q"},
		"Accept": {"rec"},
		"Review": {"pr"},
	}, laneIDs(v))
	assert.Equal(t, 5, v.Header.Open)
}

func TestBoardOrdersALaneByUrgencyThenLongestWaiting(t *testing.T) {
	v := drawBoard(t, `{cards: [`+
		card("low", "input", "Low", ago(5*time.Hour))+`,`+
		card("normal-new", "input", "Normal", ago(time.Minute))+`,`+
		card("urgent", "input", "Urgent", ago(time.Minute))+`,`+
		card("normal-old", "input", "Normal", ago(3*time.Hour))+`,`+
		card("high", "input", "High", ago(time.Minute))+`]}`)

	assert.Equal(t, []string{"urgent", "high", "normal-old", "normal-new", "low"}, laneIDs(v)["Answer"])
}

func TestBoardCardCarriesWhatTheCardShows(t *testing.T) {
	v := drawBoard(t, `{cards: [{id: "ENG-7-pr12", data: {
		kind: "review", urgency: "High", title: "Ready to merge", body: "The PR is green.",
		recommendation: "Merge it.", emoji: "👀", ticket: "ENG-7",
		ticketUrl: "https://linear.app/x/issue/ENG-7", pr: {number: 12, url: "https://github.com/o/r/pull/12"},
		since: "`+ago(25*time.Minute)+`", quick: ["Merge"], reply: true}}]}`)

	got := v.Lanes[2].Cards[0]
	assert.Equal(t, boardCard{
		ID: "ENG-7-pr12", Kind: "review", KindLabel: "Code review", Urgency: "High", Head: "High",
		Title: "Ready to merge", Body: "The PR is green.", Recommendation: "Merge it.", Emoji: "👀",
		Ticket: "ENG-7", TicketURL: "https://linear.app/x/issue/ENG-7",
		PR:  &boardPR{Label: "PR #12", URL: "https://github.com/o/r/pull/12"},
		Age: "25 min ago",
	}, got)
}

func TestBoardHeadNamesTheKindOfAnAnswerCard(t *testing.T) {
	v := drawBoard(t, `{cards: [`+card("q", "input", "Urgent", ago(time.Minute))+`]}`)
	assert.Equal(t, "Urgent · Question", v.Lanes[0].Cards[0].Head)
}

func TestBoardCardWithNoPRHasNoPRLink(t *testing.T) {
	v := drawBoard(t, `{cards: [`+card("q", "input", "Normal", ago(time.Minute))+`]}`)
	assert.Nil(t, v.Lanes[0].Cards[0].PR)
}

// Card text can come from a worker's closing message, which can quote a web page. The view
// passes markup through untouched for the page to set as text, and drops every non-https link.
// Nothing automated checks that the page sets it as text.
func TestBoardPassesMarkupThroughAndLinksOnlyHTTPS(t *testing.T) {
	v := drawBoard(t, `{cards: [{id: "x", data: {
		kind: "input", urgency: "Normal", title: "<img src=x onerror=alert(1)>", body: "<b>hi</b>",
		ticket: "ENG-1", ticketUrl: "javascript:alert(1)",
		pr: {number: 3, url: "http://github.com/o/r/pull/3"}, since: "`+ago(time.Minute)+`"}}],
		activity: [{id: "ENG-1", data: {head: "Waiting", text: "x", ticket: "ENG-1",
		ticketUrl: "data:text/html,<script>", decision: {text: "d", url: "javascript:x", at: "`+ago(time.Minute)+`"},
		at: "`+ago(time.Minute)+`"}}]}`)

	c := v.Lanes[0].Cards[0]
	assert.Equal(t, "<img src=x onerror=alert(1)>", c.Title)
	assert.Equal(t, "<b>hi</b>", c.Body)
	assert.Empty(t, c.TicketURL)
	assert.Equal(t, &boardPR{Label: "PR #3"}, c.PR)
	assert.Empty(t, v.Activity[0].TicketURL)
	assert.Empty(t, v.Activity[0].Decision.URL)
}

func TestBoardDrawsOneActivityEntryPerTicketNewestFirst(t *testing.T) {
	v := drawBoard(t, `{activity: [
		{id: "ENG-1", data: {head: "Waiting on CI", text: "CI runs.", emoji: "🟡", ticket: "ENG-1",
		  ticketUrl: "https://linear.app/x/issue/ENG-1", at: "`+ago(2*time.Hour)+`"}},
		{id: "ENG-2", data: {head: "Decided without you", text: "Told the worker to go on.", ticket: "ENG-2",
		  ticketUrl: "https://linear.app/x/issue/ENG-2", pr: {number: 9, url: "https://github.com/o/r/pull/9"},
		  at: "`+ago(10*time.Minute)+`",
		  decision: {text: "Retry for 24 hours", url: "https://linear.app/x/issue/ENG-2#comment-1", at: "`+ago(10*time.Minute)+`"}}}]}`)

	require.Len(t, v.Activity, 2)
	newest := v.Activity[0]
	assert.Equal(t, "ENG-2", newest.ID)
	assert.Equal(t, &boardPR{Label: "PR #9", URL: "https://github.com/o/r/pull/9"}, newest.PR)
	require.NotNil(t, newest.Decision)
	assert.Equal(t, "Retry for 24 hours", newest.Decision.Text)
	assert.Equal(t, "https://linear.app/x/issue/ENG-2#comment-1", newest.Decision.URL)
	assert.Equal(t, "10 min ago", newest.Decision.Age)
	assert.Equal(t, "ENG-1", v.Activity[1].ID)
	assert.Nil(t, v.Activity[1].PR)
	assert.Nil(t, v.Activity[1].Decision)
	assert.Equal(t, "2 h ago", v.Activity[1].Age)
	assert.Equal(t, 0, v.Header.Open)
}

func TestBoardHeaderSaysWhenTheManagerLastWrote(t *testing.T) {
	for _, tt := range []struct {
		name, records, updated, trouble string
	}{
		{"never", `{}`, "the manager has not written yet", ""},
		{"minutes", `{wake: {at: "` + ago(3*time.Minute) + `"}}`, "last updated by the manager 3 min ago", ""},
		{"hours", `{wake: {at: "` + ago(5*time.Hour) + `"}}`, "last updated by the manager 5 h ago", ""},
		{"just now", `{wake: {at: "` + ago(10*time.Second) + `"}}`, "last updated by the manager just now", ""},
		{"days", `{wake: {at: "` + ago(50*time.Hour) + `"}}`, "last updated by the manager 2 days ago", ""},
		{"trouble", `{wake: {at: "` + ago(time.Minute) + `", trouble: "dispatch: not running"}}`,
			"last updated by the manager 1 min ago", "dispatch: not running"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := drawBoard(t, tt.records)
			assert.Equal(t, tt.updated, v.Header.Updated)
			assert.Equal(t, tt.trouble, v.Header.Trouble)
		})
	}
}

func TestBoardDrawsEmptyLanesWithNoRecords(t *testing.T) {
	v := drawBoard(t, `{cards: [], activity: [], wake: null}`)
	assert.Equal(t, map[string][]string{"Answer": {}, "Accept": {}, "Review": {}}, laneIDs(v))
	assert.Empty(t, v.Activity)
}

func TestBoardShowsASecurityAlertAsAnUrgentAnswerCard(t *testing.T) {
	v := drawBoard(t, `{cards: [`+
		card("q", "input", "High", ago(3*time.Hour))+`,`+
		card("ENG-1-security", "security", "Urgent", ago(time.Minute))+`]}`)

	assert.Equal(t, []string{"ENG-1-security", "q"}, laneIDs(v)["Answer"])
	sec := v.Lanes[0].Cards[0]
	assert.Equal(t, "Urgent · Security alert", sec.Head)
	assert.Equal(t, "https://linear.app/x/issue/ENG-1", sec.TicketURL)
}

// Activity text can quote a worker's closing message too. Nothing automated checks that the
// page sets it as text.
func TestBoardPassesActivityMarkupThrough(t *testing.T) {
	v := drawBoard(t, `{activity: [{id: "ENG-1", data: {head: "<i>Waiting</i>", text: "<script>x()</script>",
		ticket: "ENG-1", ticketUrl: "https://linear.app/x/issue/ENG-1", at: "`+ago(time.Minute)+`",
		decision: {text: "<a href=javascript:x>go</a>", url: "https://linear.app/x/issue/ENG-1#c", at: "`+ago(time.Minute)+`"}}}]}`)

	require.Len(t, v.Activity, 1)
	a := v.Activity[0]
	assert.Equal(t, "<i>Waiting</i>", a.Head)
	assert.Equal(t, "<script>x()</script>", a.Text)
	require.NotNil(t, a.Decision)
	assert.Equal(t, "<a href=javascript:x>go</a>", a.Decision.Text)
}

// The tests below cover answering on the board. Their types decode the parts of the view
// that show an answer: a card's controls and grey state, and a taken answer's notice.
// docs/board-hand-check.md covers what they cannot: the page in a browser
// and the manager's writes to the artifact database.

type answerView struct {
	Header struct {
		Open int `json:"open"`
	} `json:"header"`
	Lanes []struct {
		Name  string         `json:"name"`
		Cards []answeredCard `json:"cards"`
	} `json:"lanes"`
	Activity []struct {
		ID      string        `json:"id"`
		Ticket  string        `json:"ticket"`
		Head    string        `json:"head"`
		Notices []boardNotice `json:"notices"`
	} `json:"activity"`
}

type answeredCard struct {
	ID         string   `json:"id"`
	Head       string   `json:"head"`
	Title      string   `json:"title"`
	Ticket     string   `json:"ticket"`
	Quick      []string `json:"quick"`
	Reply      bool     `json:"reply"`
	Answered   bool     `json:"answered"`
	AnswerText string   `json:"answerText"`
	Gone       bool     `json:"gone"`
}

type boardNotice struct {
	Label  string `json:"label"`
	Said   string `json:"said"`
	Reason string `json:"reason"`
	Link   string `json:"link"`
}

// runBoard evaluates a JavaScript expression with board.js loaded and decodes its value into out.
func runBoard(t *testing.T, expr string, out any) {
	t.Helper()
	src, err := os.ReadFile("skills/manage/board/board.js")
	require.NoError(t, err)
	vm := sobek.New()
	_, err = vm.RunScript("board.js", string(src))
	require.NoError(t, err)
	v, err := vm.RunString("JSON.stringify(" + expr + ")")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(v.String()), out))
}

func drawAnswers(t *testing.T, records string) answerView {
	t.Helper()
	var v answerView
	runBoard(t, "boardView("+records+", "+boardNowMillis()+")", &v)
	return v
}

func boardNowMillis() string {
	b, _ := json.Marshal(boardNow.UnixMilli())
	return string(b)
}

const answerableCard = `{id: "ENG-7-2026-11-14T06-40-00-123Z", data: {
	kind: "input", urgency: "High", title: "Retry for how long?", body: "The worker asks.",
	recommendation: "Retry for 24 hours.", quick: ["24 hours", "Never"], reply: true,
	ticket: "ENG-7", ticketUrl: "https://linear.app/x/issue/ENG-7",
	turn: "2026-11-14T06:40:00.123Z", since: "2026-12-16T11:00:00Z"}}`

func TestBoardCardOffersItsQuickAnswersAndReply(t *testing.T) {
	v := drawAnswers(t, `{cards: [`+answerableCard+`]}`)

	c := v.Lanes[0].Cards[0]
	assert.Equal(t, []string{"24 hours", "Never"}, c.Quick)
	assert.True(t, c.Reply)
	assert.False(t, c.Answered)
	assert.Empty(t, c.AnswerText)
}

func TestBoardCardNeverOffersMoreThan2QuickAnswers(t *testing.T) {
	v := drawAnswers(t, `{cards: [{id: "x", data: {kind: "input", quick: ["a", "", "b", "c"], reply: true}}]}`)
	assert.Equal(t, []string{"a", "b"}, v.Lanes[0].Cards[0].Quick)
}

// A card for an unauthorized test change or a peer review is stored with no quick answers and
// no Reply, and a security card whose step is a merge with Reply only.
func TestBoardCardShowsOnlyTheControlsItsCardStores(t *testing.T) {
	for _, tt := range []struct {
		name, card string
		quick      []string
		reply      bool
	}{
		{"no controls", `{kind: "approval", quick: [], reply: false}`, []string{}, false},
		{"controls never stored", `{kind: "input"}`, []string{}, false},
		{"reply only", `{kind: "security", quick: [], reply: true}`, []string{}, true},
		{"reply stored as text", `{kind: "input", quick: "Approve", reply: "false"}`, []string{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := drawAnswers(t, `{cards: [{id: "x", data: `+tt.card+`}]}`)
			c := v.Lanes[0].Cards[0]
			assert.Equal(t, tt.quick, c.Quick)
			assert.Equal(t, tt.reply, c.Reply)
		})
	}
}

func TestBoardCardIsGreyWhileItsAnswerStands(t *testing.T) {
	for _, tt := range []struct {
		name, answers, text string
		answered            bool
		open                int
	}{
		{"no answer", `[]`, "", false, 1},
		{"a quick answer", `[{id: "ENG-7-2026-11-14T06-40-00-123Z", data: {said: "Never", reply: false, withdrawn: false}}]`, "Never", true, 0},
		{"a reply", `[{id: "ENG-7-2026-11-14T06-40-00-123Z", data: {said: "Only for 5xx", reply: true, withdrawn: false}}]`, "Replied: Only for 5xx", true, 0},
		{"withdrawn by Undo", `[{id: "ENG-7-2026-11-14T06-40-00-123Z", data: {said: "Never", reply: false, withdrawn: true}}]`, "", false, 1},
		{"an answer to another card", `[{id: "ENG-8-pr3", data: {said: "Never", withdrawn: false, kind: "review"}}]`, "", false, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := drawAnswers(t, `{cards: [`+answerableCard+`], answers: `+tt.answers+`}`)
			require.Len(t, v.Lanes[0].Cards, 1)
			c := v.Lanes[0].Cards[0]
			assert.Equal(t, tt.answered, c.Answered)
			assert.Equal(t, tt.text, c.AnswerText)
			assert.False(t, c.Gone)
			assert.Equal(t, tt.open, v.Header.Open)
		})
	}
}

// A card keeps its place when it turns grey, and a manager rewrite of a grey card leaves it grey.
func TestBoardGreyCardKeepsItsPlaceAndSurvivesARewrite(t *testing.T) {
	answers := `answers: [{id: "urgent", data: {said: "Yes", reply: false, withdrawn: false}}]`
	v := drawAnswers(t, `{cards: [`+
		card("normal", "input", "Normal", ago(time.Hour))+`,`+
		card("urgent", "input", "Urgent", ago(time.Minute))+`], `+answers+`}`)
	assert.Equal(t, "urgent", v.Lanes[0].Cards[0].ID)
	assert.True(t, v.Lanes[0].Cards[0].Answered)
	assert.Equal(t, 1, v.Header.Open)

	rewritten := drawAnswers(t, `{cards: [{id: "urgent", data: {kind: "input", urgency: "Urgent", title: "New words"}}], `+answers+`}`)
	got := rewritten.Lanes[0].Cards[0]
	assert.Equal(t, "New words", got.Title)
	assert.True(t, got.Answered)
	assert.Equal(t, "Yes", got.AnswerText)
}

func TestBoardDrawsAnAnswerWhoseCardIsGone(t *testing.T) {
	v := drawAnswers(t, `{cards: [`+card("q", "input", "Urgent", ago(time.Hour))+`], answers: [
		{id: "ENG-9-pr4", data: {said: "Ship it", reply: true, answeredAt: "`+ago(time.Minute)+`", withdrawn: false,
		  recommendation: "Merge.", ticket: "ENG-9", title: "Ready to merge", kind: "review"}},
		{id: "ENG-3-start", data: {said: "Start it", withdrawn: true, ticket: "ENG-3", title: "Start ENG-3", kind: "recommendation"}}]}`)

	require.Len(t, v.Lanes[2].Cards, 1)
	assert.Equal(t, answeredCard{
		ID: "ENG-9-pr4", Head: "Answer to a card that is gone", Title: "Ready to merge", Ticket: "ENG-9",
		Quick: []string{}, Answered: true, AnswerText: "Replied: Ship it", Gone: true,
	}, v.Lanes[2].Cards[0])
	// A withdrawn answer with no card has nothing left to take back.
	assert.Empty(t, v.Lanes[1].Cards)
	assert.Equal(t, 1, v.Header.Open)
}

func taken(id, ticket, state, said, answeredAt, more string) string {
	return `{id: "` + id + `", data: {state: "` + state + `", said: "` + said + `", ticket: "` + ticket +
		`", answeredAt: "` + answeredAt + `"` + more + `}}`
}

func TestBoardShowsATakenAnswerThatDidNotReachItsWorker(t *testing.T) {
	const entry = `activity: [{id: "ENG-7", data: {head: "Waiting on you", text: "x", ticket: "ENG-7", at: "2026-12-16T11:00:00Z"}}]`
	for _, tt := range []struct {
		name, state, more string
		notices           []boardNotice
	}{
		{"taken", "taken", ``, []boardNotice{}},
		{"sending", "sending", ``, []boardNotice{}},
		{"passed on", "passed on", ``, []boardNotice{}},
		{"an unknown state", "lost", ``, []boardNotice{}},
		{"held", "held", `, reason: "ENG-7's worker is working; nothing sent"`,
			[]boardNotice{{Label: "Your answer is held", Said: "Never", Reason: "ENG-7's worker is working; nothing sent"}}},
		{"not sent", "not sent", `, reason: "this turn already has a decision", link: "https://linear.app/x/issue/ENG-7#comment-2"`,
			[]boardNotice{{Label: "Your answer was not sent", Said: "Never", Reason: "this turn already has a decision", Link: "https://linear.app/x/issue/ENG-7#comment-2"}}},
		{"not sent, link not https", "not sent", `, reason: "you answered in chat", link: "javascript:x"`,
			[]boardNotice{{Label: "Your answer was not sent", Said: "Never", Reason: "you answered in chat"}}},
		{"may not have been sent", "may not have been sent", ``,
			[]boardNotice{{Label: "Your answer may not have been sent", Said: "Never"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := drawAnswers(t, `{`+entry+`, taken: [`+taken("t1", "ENG-7", tt.state, "Never", ago(time.Hour), tt.more)+`]}`)
			require.Len(t, v.Activity, 1)
			assert.Equal(t, "Waiting on you", v.Activity[0].Head)
			assert.Equal(t, tt.notices, v.Activity[0].Notices)
		})
	}
}

func TestBoardShowsUndeliveredAnswersFirstAndOldestFirstWithinATicket(t *testing.T) {
	v := drawAnswers(t, `{activity: [
		{id: "ENG-1", data: {head: "Waiting on CI", ticket: "ENG-1", at: "`+ago(time.Minute)+`"}},
		{id: "ENG-2", data: {head: "Waiting on you", ticket: "ENG-2", at: "`+ago(5*time.Hour)+`"}}],
		taken: [`+
		taken("b", "ENG-2", "held", "second", ago(time.Minute), ``)+`,`+
		taken("a", "ENG-2", "held", "first", ago(time.Hour), `, reply: true`)+`]}`)

	require.Len(t, v.Activity, 2)
	assert.Equal(t, "ENG-2", v.Activity[0].ID)
	assert.Equal(t, []boardNotice{
		{Label: "Your answer is held", Said: "Replied: first"},
		{Label: "Your answer is held", Said: "second"},
	}, v.Activity[0].Notices)
	assert.Equal(t, "ENG-1", v.Activity[1].ID)
	assert.Empty(t, v.Activity[1].Notices)
}

// The manager deletes a closed ticket's activity entry. An answer it could not deliver is
// still shown, under an entry of its own.
func TestBoardShowsAnUndeliveredAnswerWhoseTicketHasNoActivityEntry(t *testing.T) {
	v := drawAnswers(t, `{taken: [`+taken("t1", "ENG-4", "may not have been sent", "<b>Start it</b>", ago(time.Hour), ``)+`]}`)

	require.Len(t, v.Activity, 1)
	assert.Equal(t, "ENG-4", v.Activity[0].Ticket)
	assert.Equal(t, []boardNotice{{Label: "Your answer may not have been sent", Said: "<b>Start it</b>"}}, v.Activity[0].Notices)
}

type boardAnswer struct {
	Said           string  `json:"said"`
	Reply          bool    `json:"reply"`
	AnsweredAt     string  `json:"answeredAt"`
	Withdrawn      bool    `json:"withdrawn"`
	Recommendation string  `json:"recommendation"`
	Ticket         string  `json:"ticket"`
	Title          string  `json:"title"`
	Kind           string  `json:"kind"`
	Turn           *string `json:"turn"`
}

// answerOn draws the board from records, then builds the answer the page would write for a tap
// on the first card of the first lane that has one.
func answerOn(t *testing.T, records, tap, prior string) *boardAnswer {
	t.Helper()
	var a *boardAnswer
	runBoard(t, `answerFor(boardView(`+records+`, 0).lanes.filter(function (l) { return l.cards.length; })[0].cards[0], `+
		tap+`, `+prior+`, `+boardNowMillis()+`)`, &a)
	return a
}

func TestAnswerCopiesTheCardAsTheUserSawIt(t *testing.T) {
	a := answerOn(t, `{cards: [`+answerableCard+`]}`, `{said: "24 hours", reply: false}`, `null`)

	require.NotNil(t, a)
	assert.Equal(t, boardAnswer{
		Said: "24 hours", AnsweredAt: "2026-12-16T12:00:00.000Z",
		Recommendation: "Retry for 24 hours.", Ticket: "ENG-7", Title: "Retry for how long?", Kind: "input",
		Turn: new("2026-11-14T06:40:00.123Z"),
	}, *a)
}

func TestAnswerToACardThatAnswersNoTurnCarriesNoTurn(t *testing.T) {
	a := answerOn(t, `{cards: [{id: "ENG-7-pr12", data: {kind: "review", title: "Ready", ticket: "ENG-7", reply: true}}]}`,
		`{said: "  Fix the docs first.  ", reply: true}`, `null`)

	require.NotNil(t, a)
	assert.Equal(t, boardAnswer{
		Said: "Fix the docs first.", Reply: true, AnsweredAt: "2026-12-16T12:00:00.000Z",
		Ticket: "ENG-7", Title: "Ready", Kind: "review",
	}, *a)
}

func TestAnswerWithNoWordsWritesNothing(t *testing.T) {
	assert.Nil(t, answerOn(t, `{cards: [`+answerableCard+`]}`, `{said: "  \n ", reply: true}`, `null`))
}

// Undo is a write, not a delete, so the manager's taking write is refused after it.
func TestUndoMarksTheStoredAnswerWithdrawn(t *testing.T) {
	const stored = `{said: "Never", reply: false, answeredAt: "2026-12-16T11:30:00.000Z", withdrawn: false,
		recommendation: "Retry for 24 hours.", ticket: "ENG-7", title: "Old title", kind: "input", turn: "2026-11-14T06:40:00.123Z"}`
	a := answerOn(t, `{cards: [`+answerableCard+`]}`, `{undo: true}`, stored)

	require.NotNil(t, a)
	assert.Equal(t, boardAnswer{
		Said: "Never", AnsweredAt: "2026-12-16T11:30:00.000Z", Withdrawn: true,
		Recommendation: "Retry for 24 hours.", Ticket: "ENG-7", Title: "Old title", Kind: "input",
		Turn: new("2026-11-14T06:40:00.123Z"),
	}, *a)
	assert.Nil(t, answerOn(t, `{cards: [`+answerableCard+`]}`, `{undo: true}`, `null`))
}

// After Undo the other quick answer replaces the withdrawn one.
func TestAnswerAfterUndoStandsAgain(t *testing.T) {
	a := answerOn(t, `{cards: [`+answerableCard+`], answers: [{id: "ENG-7-2026-11-14T06-40-00-123Z", data: {said: "Never", withdrawn: true}}]}`,
		`{said: "24 hours", reply: false}`, `{said: "Never", withdrawn: true}`)

	require.NotNil(t, a)
	assert.Equal(t, "24 hours", a.Said)
	assert.False(t, a.Withdrawn)
}

// tapAndDraw draws the board, writes what answerFor returns for each tap in turn to
// answers/<id of the first card drawn>, as the page does, and draws the board again. answers
// is what answers/ holds before the first tap, and taps is a JavaScript array.
func tapAndDraw(t *testing.T, cards, answers, taps string) answerView {
	t.Helper()
	var v answerView
	runBoard(t, `(function () {
		var cards = `+cards+`, answers = `+answers+`;
		`+taps+`.forEach(function (tap) {
			var card = boardView({cards: cards, answers: answers}, 0).lanes.filter(function (l) { return l.cards.length; })[0].cards[0];
			var prior = answers.filter(function (a) { return a.id === card.id; })[0];
			var doc = answerFor(card, tap, prior ? prior.data : null, `+boardNowMillis()+`);
			if (!doc) return;
			answers = answers.filter(function (a) { return a.id !== card.id; }).concat([{id: card.id, data: doc}]);
		});
		return boardView({cards: cards, answers: answers}, `+boardNowMillis()+`);
	})()`, &v)
	return v
}

// What answerFor returns is what boardView reads back from answers/, so each tap is checked
// by drawing the board from the document the tap wrote.
func TestBoardCardFollowsWhatEachTapWrites(t *testing.T) {
	for _, tt := range []struct {
		name, taps, text string
		answered         bool
		open             int
	}{
		{"a quick answer", `[{said: "24 hours", reply: false}]`, "24 hours", true, 0},
		{"a reply", `[{said: "Only for 5xx", reply: true}]`, "Replied: Only for 5xx", true, 0},
		{"a reply with no words", `[{said: "  ", reply: true}]`, "", false, 1},
		{"undo", `[{said: "24 hours", reply: false}, {undo: true}]`, "", false, 1},
		{"undo then the other quick answer", `[{said: "24 hours", reply: false}, {undo: true}, {said: "Never", reply: false}]`, "Never", true, 0},
		{"undo twice", `[{said: "24 hours", reply: false}, {undo: true}, {undo: true}]`, "", false, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := tapAndDraw(t, `[`+answerableCard+`]`, `[]`, tt.taps)
			require.Len(t, v.Lanes[0].Cards, 1)
			c := v.Lanes[0].Cards[0]
			assert.Equal(t, tt.answered, c.Answered)
			assert.Equal(t, tt.text, c.AnswerText)
			assert.False(t, c.Gone)
			assert.Equal(t, tt.open, v.Header.Open)
		})
	}
}

// Undo on an answer whose card is gone keeps every field the manager takes it from, and the
// board then draws nothing for it.
func TestUndoOnAnAnswerWhoseCardIsGoneWithdrawsIt(t *testing.T) {
	const stored = `{said: "Never", reply: false, answeredAt: "2026-12-16T11:30:00.000Z", withdrawn: false,
		recommendation: "Retry for 24 hours.", ticket: "ENG-7", title: "Retry for how long?", kind: "input", turn: "2026-11-14T06:40:00.123Z"}`
	const answers = `[{id: "ENG-7-2026-11-14T06-40-00-123Z", data: ` + stored + `}]`

	a := answerOn(t, `{answers: `+answers+`}`, `{undo: true}`, stored)
	require.NotNil(t, a)
	assert.Equal(t, boardAnswer{
		Said: "Never", AnsweredAt: "2026-12-16T11:30:00.000Z", Withdrawn: true,
		Recommendation: "Retry for 24 hours.", Ticket: "ENG-7", Title: "Retry for how long?", Kind: "input",
		Turn: new("2026-11-14T06:40:00.123Z"),
	}, *a)

	v := tapAndDraw(t, `[]`, answers, `[{undo: true}]`)
	for _, lane := range v.Lanes {
		assert.Empty(t, lane.Cards)
	}
	assert.Equal(t, 0, v.Header.Open)
}

// A Review card stays after its Reply is taken. With the board answer deleted it is no longer
// grey and offers Reply again, whatever became of the taken answer.
func TestBoardReviewCardIsNotGreyOnceItsReplyIsTaken(t *testing.T) {
	const review = `{id: "ENG-7-pr12", data: {kind: "review", urgency: "Normal", title: "Ready to merge", ticket: "ENG-7",
		pr: {number: 12, url: "https://github.com/o/r/pull/12"}, quick: [], reply: true, since: "2026-12-16T11:00:00Z"}}`
	const entry = `{id: "ENG-7", data: {head: "Waiting on you", ticket: "ENG-7", at: "2026-12-16T11:00:00Z"}}`
	for _, tt := range []struct {
		name, state, answers, text string
		answered                   bool
		open                       int
		notices                    []boardNotice
	}{
		{"taken", "taken", `[]`, "", false, 1, []boardNotice{}},
		{"sending", "sending", `[]`, "", false, 1, []boardNotice{}},
		{"held", "held", `[]`, "", false, 1, []boardNotice{{Label: "Your answer is held", Said: "Replied: Fix the docs"}}},
		{"may not have been sent", "may not have been sent", `[]`, "", false, 1,
			[]boardNotice{{Label: "Your answer may not have been sent", Said: "Replied: Fix the docs"}}},
		{"a second Reply while the first is held", "held",
			`[{id: "ENG-7-pr12", data: {said: "And the changelog", reply: true, withdrawn: false}}]`, "Replied: And the changelog", true, 0,
			[]boardNotice{{Label: "Your answer is held", Said: "Replied: Fix the docs"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := drawAnswers(t, `{cards: [`+review+`], answers: `+tt.answers+`, activity: [`+entry+`], taken: [`+
				taken("ENG-7-pr12-2026-12-16T11-30-00Z", "ENG-7", tt.state, "Fix the docs", ago(30*time.Minute), `, reply: true, card: "ENG-7-pr12"`)+`]}`)

			require.Len(t, v.Lanes[2].Cards, 1)
			c := v.Lanes[2].Cards[0]
			assert.Equal(t, "ENG-7-pr12", c.ID)
			assert.Equal(t, tt.answered, c.Answered)
			assert.Equal(t, tt.text, c.AnswerText)
			assert.True(t, c.Reply)
			assert.False(t, c.Gone)
			assert.Equal(t, tt.open, v.Header.Open)
			require.Len(t, v.Activity, 1)
			assert.Equal(t, tt.notices, v.Activity[0].Notices)
		})
	}
}

func TestBoardSecurityCardWithNoQuickAnswersKeepsItsPRLinkAndReply(t *testing.T) {
	var v struct {
		Lanes []struct {
			Cards []struct {
				Body  string   `json:"body"`
				PR    *boardPR `json:"pr"`
				Quick []string `json:"quick"`
				Reply bool     `json:"reply"`
			} `json:"cards"`
		} `json:"lanes"`
	}
	runBoard(t, `boardView({cards: [{id: "ENG-5-security", data: {kind: "security", urgency: "Urgent",
		title: "CVE in a dependency", body: "Merge PR #31 yourself. The manager never merges.", ticket: "ENG-5",
		pr: {number: 31, url: "https://github.com/o/r/pull/31"}, quick: [], reply: true}}]}, `+boardNowMillis()+`)`, &v)

	require.Len(t, v.Lanes[0].Cards, 1)
	c := v.Lanes[0].Cards[0]
	assert.Equal(t, "Merge PR #31 yourself. The manager never merges.", c.Body)
	assert.Equal(t, &boardPR{Label: "PR #31", URL: "https://github.com/o/r/pull/31"}, c.PR)
	assert.Empty(t, c.Quick)
	assert.True(t, c.Reply)
}

// board.js says an answer whose card is gone is drawn last in the lane its card was in, so it
// never sits above a card that still waits on the user.
func TestBoardDrawsAnAnswerWhoseCardIsGoneLastInItsLane(t *testing.T) {
	v := drawAnswers(t, `{cards: [`+
		card("low-new", "input", "Low", ago(time.Minute))+`,`+
		card("urgent", "input", "Urgent", ago(time.Minute))+`], answers: [
		{id: "gone", data: {said: "Never", withdrawn: false, answeredAt: "`+ago(time.Hour)+`", ticket: "ENG-9", title: "Retry?", kind: "input"}}]}`)

	require.Len(t, v.Lanes[0].Cards, 3)
	assert.Equal(t, []string{"urgent", "low-new", "gone"},
		[]string{v.Lanes[0].Cards[0].ID, v.Lanes[0].Cards[1].ID, v.Lanes[0].Cards[2].ID})
}
