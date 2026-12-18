// The board's logic, kept apart from the page so board_page_test.go can run it
// under sobek. The page calls boardView with what the database holds and draws
// what it returns, every string as text, and calls answerFor for what it writes.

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

// What the Manager activity lane says above a taken answer that did not reach its worker.
// A taken answer in any other state is on its way or delivered, and shows nothing.
var NOTICE_LABELS = {
  'held': 'Your answer is held',
  'not sent': 'Your answer was not sent',
  'may not have been sent': 'Your answer may not have been sent'
};

function answerText(a) {
  return (a.reply ? 'Replied: ' : '') + str(a.said);
}

// boardView turns the stored records into what the page draws.
//   records.cards     [{id, data}] from cards/
//   records.answers   [{id, data}] from answers/, each under its card's id
//   records.taken     [{id, data}] from taken/
//   records.activity  [{id, data}] from activity/
//   records.wake      the data of manager/wake, or null
//   now               the time to measure ages from, in milliseconds
function boardView(records, now) {
  // A card is grey while it has an answer that is not withdrawn. Nothing stores grey.
  var answers = {};
  (records.answers || []).forEach(function (doc) {
    if (doc.data && !doc.data.withdrawn) answers[str(doc.id)] = doc.data;
  });
  var cards = (records.cards || []).map(function (doc) {
    var c = doc.data || {};
    var kind = KIND_LABELS[c.kind] ? c.kind : 'input';
    var urgency = URGENCY_RANK[c.urgency] != null ? c.urgency : 'Normal';
    var answer = answers[str(doc.id)];
    delete answers[str(doc.id)];
    return {
      id: str(doc.id), kind: kind, kindLabel: KIND_LABELS[kind], urgency: urgency,
      head: urgency + (kind === 'review' || kind === 'recommendation' ? '' : ' · ' + KIND_LABELS[kind]),
      title: str(c.title), body: str(c.body), recommendation: str(c.recommendation),
      emoji: str(c.emoji), ticket: str(c.ticket), ticketUrl: https(c.ticketUrl),
      pr: prOf(c.pr), since: str(c.since), age: age(c.since, now), turn: str(c.turn),
      quick: (Array.isArray(c.quick) ? c.quick : []).map(function (q) { return str(q).trim(); }).filter(Boolean).slice(0, 2),
      reply: c.reply === true,
      answered: !!answer, answerText: answer ? answerText(answer) : '', gone: false
    };
  });
  // An answer left without a card: the manager removed the card as the user tapped it. It is
  // drawn so the user can still take it back, last in the lane its card was in.
  Object.keys(answers).forEach(function (id) {
    var a = answers[id];
    var kind = KIND_LABELS[a.kind] ? a.kind : 'input';
    cards.push({
      id: id, kind: kind, kindLabel: KIND_LABELS[kind], urgency: 'Low', head: 'Answer to a card that is gone',
      title: str(a.title), body: '', recommendation: str(a.recommendation),
      emoji: '', ticket: str(a.ticket), ticketUrl: '', pr: null,
      since: str(a.answeredAt), age: age(a.answeredAt, now), turn: str(a.turn),
      quick: [], reply: false, answered: true, answerText: answerText(a), gone: true
    });
  });
  var byUrgency = function (a, b) {
    var d = (a.gone ? 1 : 0) - (b.gone ? 1 : 0) || URGENCY_RANK[a.urgency] - URGENCY_RANK[b.urgency];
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
      decision: d ? { text: str(d.text), url: https(d.url), age: age(d.at, now) } : null,
      notices: []
    };
  });
  // A taken answer that did not reach its worker shows under its ticket's entry, oldest first.
  // One whose ticket has no entry gets an entry of its own, so it is never hidden.
  (records.taken || []).map(function (doc) { return doc.data || {}; }).filter(function (t) {
    return NOTICE_LABELS[t.state];
  }).sort(function (a, b) {
    return (Date.parse(a.answeredAt) || 0) - (Date.parse(b.answeredAt) || 0);
  }).forEach(function (t) {
    var ticket = str(t.ticket);
    var entry = activity.filter(function (a) { return a.ticket === ticket; })[0];
    if (!entry) {
      entry = {
        id: ticket, head: '', text: '', emoji: '', ticket: ticket, ticketUrl: '', pr: null,
        at: '', age: '', decision: null, notices: []
      };
      activity.push(entry);
    }
    entry.notices.push({
      label: NOTICE_LABELS[t.state], said: answerText(t), reason: str(t.reason), link: https(t.link)
    });
  });
  // Entries with an undelivered answer come first, then the newest.
  activity.sort(function (a, b) {
    var d = (b.notices.length ? 1 : 0) - (a.notices.length ? 1 : 0);
    if (d) return d;
    return (Date.parse(b.at) || 0) - (Date.parse(a.at) || 0);
  });
  var wake = records.wake || null;
  return {
    header: {
      open: cards.filter(function (c) { return !c.answered; }).length,
      updated: wake ? 'last updated by the manager ' + age(wake.at, now) : 'the manager has not written yet',
      trouble: wake ? str(wake.trouble) : ''
    },
    lanes: lanes,
    activity: activity
  };
}

// answerFor builds the document the page writes to answers/<card id>, or null when there is
// nothing to write. The page never deletes that document, since the manager's taking write
// carries the version it read and is refused after any write here.
//   card   the card as boardView drew it
//   tap    {said, reply} for a quick answer or a Reply, {undo: true} for Undo
//   prior  the stored answer, which Undo marks withdrawn
//   now    the time of the tap, in milliseconds
function answerFor(card, tap, prior, now) {
  if (tap.undo) {
    if (!prior) return null;
    var undone = {};
    Object.keys(prior).forEach(function (k) { undone[k] = prior[k]; });
    undone.withdrawn = true;
    return undone;
  }
  var said = str(tap.said).trim();
  if (!said) return null;
  var answer = {
    said: said, reply: tap.reply === true, answeredAt: new Date(now).toISOString(), withdrawn: false,
    recommendation: card.recommendation, ticket: card.ticket, title: card.title, kind: card.kind
  };
  if (card.turn) answer.turn = card.turn;
  return answer;
}
