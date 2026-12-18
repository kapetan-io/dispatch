// The board's logic, kept apart from the page so board_page_test.go can run it
// under sobek. The page calls boardView with what the database holds and draws
// what it returns, every string as text.

var LANES = [
  { name: 'Answer', kinds: ['security', 'approval', 'input'] },
  { name: 'Accept', kinds: ['recommendation'] },
  { name: 'Review', kinds: ['review'] }
];

var KIND_LABELS = {
  security: 'Security alert', approval: 'Approval', input: 'Question',
  recommendation: 'Recommendation', review: 'Code review'
};

var URGENCY_RANK = { Urgent: 0, High: 1, Normal: 2, Low: 3 };

// https returns url when it is an https:// URL and '' otherwise, so stored text
// can never become a javascript: or data: link.
function https(url) {
  return typeof url === 'string' && /^https:\/\//i.test(url) ? url : '';
}

function str(v) {
  return v == null ? '' : String(v);
}

// age says how long ago an RFC 3339 time was, as of now (milliseconds).
function age(at, now) {
  var t = Date.parse(at);
  if (isNaN(t)) return '';
  var min = Math.floor(Math.max(0, now - t) / 60000);
  if (min < 1) return 'just now';
  if (min < 60) return min + ' min ago';
  var h = Math.floor(min / 60);
  if (h < 48) return h + ' h ago';
  return Math.floor(h / 24) + ' days ago';
}

function prOf(pr) {
  if (!pr || pr.number == null) return null;
  return { label: 'PR #' + str(pr.number), url: https(pr.url) };
}

// boardView turns the stored records into what the page draws.
//   records.cards     [{id, data}] from cards/
//   records.activity  [{id, data}] from activity/
//   records.wake      the data of manager/wake, or null
//   now               the time to measure ages from, in milliseconds
function boardView(records, now) {
  var cards = (records.cards || []).map(function (doc) {
    var c = doc.data || {};
    var kind = KIND_LABELS[c.kind] ? c.kind : 'input';
    var urgency = URGENCY_RANK[c.urgency] != null ? c.urgency : 'Normal';
    return {
      id: str(doc.id), kind: kind, kindLabel: KIND_LABELS[kind], urgency: urgency,
      head: urgency + (kind === 'review' || kind === 'recommendation' ? '' : ' · ' + KIND_LABELS[kind]),
      title: str(c.title), body: str(c.body), recommendation: str(c.recommendation),
      emoji: str(c.emoji), ticket: str(c.ticket), ticketUrl: https(c.ticketUrl),
      pr: prOf(c.pr), since: str(c.since), age: age(c.since, now)
    };
  });
  var byUrgency = function (a, b) {
    var d = URGENCY_RANK[a.urgency] - URGENCY_RANK[b.urgency];
    if (d) return d;
    return (Date.parse(a.since) || 0) - (Date.parse(b.since) || 0);
  };
  var lanes = LANES.map(function (lane) {
    return {
      name: lane.name,
      cards: cards.filter(function (c) { return lane.kinds.indexOf(c.kind) >= 0; }).sort(byUrgency)
    };
  });
  var activity = (records.activity || []).map(function (doc) {
    var a = doc.data || {};
    var d = a.decision;
    return {
      id: str(doc.id), head: str(a.head), text: str(a.text), emoji: str(a.emoji),
      ticket: str(a.ticket), ticketUrl: https(a.ticketUrl), pr: prOf(a.pr),
      at: str(a.at), age: age(a.at, now),
      decision: d ? { text: str(d.text), url: https(d.url), age: age(d.at, now) } : null
    };
  }).sort(function (a, b) { return (Date.parse(b.at) || 0) - (Date.parse(a.at) || 0); });
  var wake = records.wake || null;
  return {
    header: {
      open: cards.length,
      updated: wake ? 'last updated by the manager ' + age(wake.at, now) : 'the manager has not written yet',
      trouble: wake ? str(wake.trouble) : ''
    },
    lanes: lanes,
    activity: activity
  };
}
