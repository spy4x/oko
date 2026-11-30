// The launcher's matcher: pure functions, no DOM.
//
// The Go handler inlines this file into template.html (web/embed.go), so
// it stays a classic script that sets one global, okoSearch. Deno runs its
// case table in web/search.test.js, the same way CI does.
//
// It ports the behaviour of @spy4x/search (ts-libs) without MiniSearch:
//   - every query word must match the start of a word in some field (AND);
//   - words are folded: case, accents, ё as е, Cyrillic spelled in Latin,
//     kh as h, y and j as i, so "gosuslugi" finds "ГосУслуги";
//   - only when nothing matches: the query read in the other keyboard
//     layout (ЙЦУКЕН and QWERTY), then one typo in words of 4+ letters.
globalThis.okoSearch = (function () {
  "use strict";

  // Lower is better. Ties keep config order.
  var TIER = {
    exact: 1, // the whole query is the name or an alias
    namePrefix: 2, // the whole query starts the name
    name: 3, // every word starts a word of the name or an alias
    product: 4,
    host: 5,
    description: 6,
    server: 7,
    typo: 8,
  };
  // Field order matters: a query word counts for the first field it hits.
  var FIELDS = ["name", "aliases", "product", "host", "description", "server"];
  var FIELD_TIER = {
    name: TIER.name,
    aliases: TIER.name,
    product: TIER.product,
    host: TIER.host,
    description: TIER.description,
    server: TIER.server,
  };
  var MIN_TYPO_LENGTH = 4;
  var MAX_QUERY_WORDS = 16;
  var WORD = /[\p{L}\p{N}]+/gu;

  // Keys in the same physical position, QWERTY then ЙЦУКЕН.
  var LATIN_KEYS = "qwertyuiop[]asdfghjkl;'zxcvbnm,.`";
  var CYRILLIC_KEYS = "йцукенгшщзхъфывапролджэячсмитьбюё";
  var CYRILLIC_LETTERS = "абвгґдеєжзиіклмнопрстуфхцчшщъыьэюя";
  var LATIN_SPELLINGS =
    "a b v g g d e e zh z i i k l m n o p r s t u f h ts ch sh shch _ y _ e yu ya"
      .replace(/_/g, "").split(" ");

  var layout = {};
  for (var i = 0; i < LATIN_KEYS.length; i++) {
    layout[LATIN_KEYS[i]] = CYRILLIC_KEYS[i];
    layout[CYRILLIC_KEYS[i]] = LATIN_KEYS[i];
  }

  /** The text a person meant when typing `value` in the other layout. */
  function swapLayout(value) {
    var out = "";
    for (var ch of value.toLowerCase()) out += layout[ch] || ch;
    return out;
  }

  /** One spelling for every way of writing a word. */
  function foldWord(word) {
    return word
      .normalize("NFD")
      .replace(/\p{M}+/gu, "")
      .toLowerCase()
      .replace(/[а-яґєі]/g, function (letter) {
        return LATIN_SPELLINGS[CYRILLIC_LETTERS.indexOf(letter)];
      })
      .replace(/kh/g, "h")
      .replace(/[yj]/g, "i");
  }

  /** Words of `text` with their positions; "ГосУслуги" is two words. */
  function spansOf(text) {
    var spans = [];
    var re = /\p{Ll}(?=\p{Lu})/gu;
    var cuts = [];
    var m;
    while ((m = re.exec(text))) cuts.push(m.index + 1);
    WORD.lastIndex = 0;
    while ((m = WORD.exec(text))) {
      var start = m.index;
      var end = start + m[0].length;
      for (var c = 0; c < cuts.length; c++) {
        if (cuts[c] > start && cuts[c] < end) {
          spans.push({ start: start, end: cuts[c] });
          start = cuts[c];
        }
      }
      spans.push({ start: start, end: end });
    }
    return spans;
  }

  /**
   * A field ready to match: each word folded, plus the whole field run
   * together when it has several words, so "gosuslugi" matches "ГосУслуги"
   * and "photolib" matches "Photo library".
   */
  function prepareText(text) {
    text = text || "";
    var words = spansOf(text).map(function (s) {
      var original = text.slice(s.start, s.end);
      return { folded: foldWord(original), original: original, start: s.start, end: s.end };
    });
    var compact = words.map(function (w) { return w.folded; }).join("");
    if (words.length > 1) {
      words.push({
        folded: compact,
        original: text.slice(words[0].start, words[words.length - 1].end),
        start: words[0].start,
        end: words[words.length - 1].end,
      });
    }
    return { text: text, words: words, compact: compact };
  }

  /**
   * Prepares one service for {@link rank}. `raw` has name, aliases (an
   * array), product, host, description and server; all but name optional.
   */
  function prepare(raw) {
    return {
      name: [prepareText(raw.name)],
      aliases: (raw.aliases || []).filter(Boolean).map(prepareText),
      product: [prepareText(raw.product)],
      host: [prepareText(raw.host)],
      description: [prepareText(raw.description)],
      server: [prepareText(raw.server)],
    };
  }

  function rawWords(query) {
    return (query.match(WORD) || []).slice(0, MAX_QUERY_WORDS);
  }

  function queryWords(query) {
    return rawWords(query).map(foldWord);
  }

  function restMatches(query, q, word, w) {
    for (; q < query.length; q++, w++) if (query[q] !== word[w]) return false;
    return true;
  }

  /** `query` is a prefix of `word` with at most one edit. */
  function nearPrefix(query, word) {
    var i = 0;
    while (i < query.length && query[i] === word[i]) i++;
    return i === query.length ||
      restMatches(query, i + 1, word, i + 1) || // a wrong letter
      restMatches(query, i + 1, word, i) || // a letter too many
      restMatches(query, i, word, i + 1) || // a letter missing
      (query[i] === word[i + 1] && query[i + 1] === word[i] &&
        restMatches(query, i + 2, word, i + 2)); // two letters swapped
  }

  /** The first word of `texts` that `qw` starts, or with a typo allowed. */
  function findWord(texts, qw, typo) {
    for (var t = 0; t < texts.length; t++) {
      var words = texts[t].words;
      for (var w = 0; w < words.length; w++) {
        var f = words[w].folded;
        if (f.startsWith(qw)) return { text: texts[t], word: words[w], typo: false };
      }
    }
    if (!typo || qw.length < MIN_TYPO_LENGTH) return null;
    for (t = 0; t < texts.length; t++) {
      words = texts[t].words;
      for (w = 0; w < words.length; w++) {
        if (nearPrefix(qw, words[w].folded)) return { text: texts[t], word: words[w], typo: true };
      }
    }
    return null;
  }

  /** The end of the shortest stretch of `word` whose folded form covers `length`. */
  function prefixEnd(text, word, length) {
    for (var end = word.start + 1; end < word.end; end++) {
      var letters = (text.slice(word.start, end).match(WORD) || []).join("");
      if (foldWord(letters).length >= length) return end;
    }
    return word.end;
  }

  /** How one service matches `qws`, or null when a word matches nothing. */
  function score(item, qws, typo) {
    var tier = 0;
    var hits = [];
    for (var q = 0; q < qws.length; q++) {
      var hit = null;
      for (var f = 0; f < FIELDS.length && !hit; f++) {
        hit = findWord(item[FIELDS[f]], qws[q], typo);
        if (hit) hit.field = FIELDS[f];
      }
      if (!hit) return null;
      hit.query = qws[q];
      hits.push(hit);
      tier = Math.max(tier, FIELD_TIER[hit.field]);
    }
    var compact = qws.join("");
    if (typo) tier = TIER.typo;
    else if (
      item.name[0].compact === compact ||
      item.aliases.some(function (a) { return a.compact === compact; })
    ) tier = TIER.exact;
    else if (item.name[0].compact.startsWith(compact)) tier = TIER.namePrefix;

    var marks = [];
    var nameHit = false;
    var why = null;
    hits.forEach(function (h) {
      if (h.field === "name") {
        nameHit = true;
        var length = h.typo ? h.query.length - 1 : h.query.length;
        marks.push([h.word.start, prefixEnd(h.text.text, h.word, length)]);
      }
    });
    if (!nameHit) {
      for (var v = 0; v < hits.length && !why; v++) {
        if (hits[v].field === "aliases" || hits[v].field === "host") {
          why = { field: hits[v].field === "aliases" ? "alias" : "host", value: hits[v].text.text };
        }
      }
    }
    return { tier: tier, marks: mergeRanges(marks), why: why, hits: hits };
  }

  function mergeRanges(ranges) {
    ranges.sort(function (a, b) { return a[0] - b[0]; });
    var out = [];
    ranges.forEach(function (r) {
      var last = out[out.length - 1];
      if (last && r[0] <= last[1]) last[1] = Math.max(last[1], r[1]);
      else out.push([r[0], r[1]]);
    });
    return out;
  }

  function pass(items, qws, typo) {
    var found = [];
    items.forEach(function (item, index) {
      var s = qws.length ? score(item, qws, typo) : null;
      if (s) {
        s.index = index;
        found.push(s);
      }
    });
    return found.sort(function (a, b) { return a.tier - b.tier || a.index - b.index; });
  }

  /**
   * Ranks prepared services for `query`, best first.
   *
   * Returns { hits, correction }. Each hit has index (into `items`), tier,
   * marks ([start, end) ranges of the name to highlight) and why (an
   * { field, value } for a match through a field the card does not show,
   * else null). correction is null when the query matched as typed, else
   * { kind: "layout" | "typo", query } with the query it was read as.
   */
  function rank(items, query) {
    var qws = queryWords(query);
    var hits = pass(items, qws, false);
    if (hits.length || !qws.length) return { hits: hits, correction: null };

    var swapped = swapLayout(query).trim();
    hits = pass(items, queryWords(swapped), false);
    if (hits.length) return { hits: hits, correction: { kind: "layout", query: swapped } };

    hits = pass(items, qws, true);
    if (hits.length) {
      var typed = rawWords(query);
      var corrected = hits[0].hits.map(function (h, q) {
        return h.typo ? h.word.original.toLowerCase() : typed[q];
      }).join(" ");
      return { hits: hits, correction: { kind: "typo", query: corrected } };
    }
    return { hits: [], correction: null };
  }

  return { prepare: prepare, rank: rank, foldWord: foldWord, swapLayout: swapLayout };
})();
