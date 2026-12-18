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
