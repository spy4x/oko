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
globalThis.okoSearch = (() => {
  "use strict";

  // Lower is better. Ties keep config order.
  const TIER = {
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
  const FIELDS = [
    "name",
    "aliases",
    "product",
    "host",
    "description",
    "server",
  ];
  const FIELD_TIER = {
    name: TIER.name,
    aliases: TIER.name,
    product: TIER.product,
    host: TIER.host,
    description: TIER.description,
    server: TIER.server,
  };
  const MIN_TYPO_LENGTH = 4;
  const MAX_QUERY_WORDS = 16;
  const WORD = /[\p{L}\p{N}]+/gu;

  // Keys in the same physical position, QWERTY then ЙЦУКЕН.
  const LATIN_KEYS = "qwertyuiop[]asdfghjkl;'zxcvbnm,.`";
  const CYRILLIC_KEYS = "йцукенгшщзхъфывапролджэячсмитьбюё";
  const CYRILLIC_LETTERS = "абвгґдеєжзиіклмнопрстуфхцчшщъыьэюя";
  const LATIN_SPELLINGS =
    "a b v g g d e e zh z i i k l m n o p r s t u f h ts ch sh shch _ y _ e yu ya"
      .replace(/_/g, "").split(" ");

  const layout = new Map();
  for (let i = 0; i < LATIN_KEYS.length; i++) {
    layout.set(LATIN_KEYS[i], CYRILLIC_KEYS[i]);
    layout.set(CYRILLIC_KEYS[i], LATIN_KEYS[i]);
  }

  /** The text a person meant when typing `value` in the other layout. */
  const swapLayout = (value) => {
    let out = "";
    for (const ch of value.toLowerCase()) out += layout.get(ch) ?? ch;
    return out;
  };

  /** One spelling for every way of writing a word. */
  const foldWord = (word) =>
    word
      .normalize("NFD")
      .replace(/\p{M}+/gu, "")
      .toLowerCase()
      .replace(
        /[а-яґєі]/g,
        (letter) => LATIN_SPELLINGS[CYRILLIC_LETTERS.indexOf(letter)],
      )
      .replace(/kh/g, "h")
      .replace(/[yj]/g, "i");

  /** Words of `text` with their positions; "ГосУслуги" is two words. */
  const spansOf = (text) => {
    const cuts = [...text.matchAll(/\p{Ll}(?=\p{Lu})/gu)].map((m) =>
      m.index + 1
    );
    const spans = [];
    for (const m of text.matchAll(WORD)) {
      let start = m.index;
      const end = start + m[0].length;
      for (const cut of cuts) {
        if (cut > start && cut < end) {
          spans.push({ start, end: cut });
          start = cut;
        }
      }
      spans.push({ start, end });
    }
    return spans;
  };

  /**
   * A field ready to match: each word folded, plus the whole field run
   * together when it has several words, so "gosuslugi" matches "ГосУслуги"
   * and "photolib" matches "Photo library".
   */
  const prepareText = (value) => {
    const text = value || "";
    const words = spansOf(text).map((s) => {
      const original = text.slice(s.start, s.end);
      return { folded: foldWord(original), original, ...s };
    });
    const compact = words.map((w) => w.folded).join("");
    if (words.length > 1) {
      const start = words[0].start;
      const end = words[words.length - 1].end;
      words.push({
        folded: compact,
        original: text.slice(start, end),
        start,
        end,
      });
    }
    return { text, words, compact };
  };

  /**
   * Prepares one service for {@link rank}. `raw` has name, aliases (an
   * array), product, host, description and server; all but name optional.
   */
  const prepare = (raw) => ({
    name: [prepareText(raw.name)],
    aliases: (raw.aliases ?? []).filter(Boolean).map((a) => prepareText(a)),
    product: [prepareText(raw.product)],
    host: [prepareText(raw.host)],
    description: [prepareText(raw.description)],
    server: [prepareText(raw.server)],
  });

  const rawWords = (query) =>
    (query.match(WORD) ?? []).slice(0, MAX_QUERY_WORDS);
  const queryWords = (query) => rawWords(query).map(foldWord);

  const restMatches = (query, q, word, w) => {
    for (; q < query.length; q++, w++) if (query[q] !== word[w]) return false;
    return true;
  };

  /** `query` is a prefix of `word` with at most one edit. */
  const nearPrefix = (query, word) => {
    let i = 0;
    while (i < query.length && query[i] === word[i]) i++;
    return i === query.length ||
      restMatches(query, i + 1, word, i + 1) || // a wrong letter
      restMatches(query, i + 1, word, i) || // a letter too many
      restMatches(query, i, word, i + 1) || // a letter missing
      (query[i] === word[i + 1] && query[i + 1] === word[i] &&
        restMatches(query, i + 2, word, i + 2)); // two letters swapped
  };

  /** The first word of `texts` that `qw` starts, or with a typo allowed. */
  const findWord = (texts, qw, typo) => {
    for (const text of texts) {
      for (const word of text.words) {
        if (word.folded.startsWith(qw)) return { text, word, typo: false };
      }
    }
    if (!typo || qw.length < MIN_TYPO_LENGTH) return null;
    for (const text of texts) {
      for (const word of text.words) {
        if (nearPrefix(qw, word.folded)) return { text, word, typo: true };
      }
    }
    return null;
  };

  /** The end of the shortest stretch of `word` whose folded form covers `length`. */
  const prefixEnd = (text, word, length) => {
    for (let end = word.start + 1; end < word.end; end++) {
      const letters = (text.slice(word.start, end).match(WORD) ?? []).join("");
      if (foldWord(letters).length >= length) return end;
    }
    return word.end;
  };

  const mergeRanges = (ranges) => {
    ranges.sort((a, b) => a[0] - b[0]);
    const out = [];
    for (const r of ranges) {
      const last = out[out.length - 1];
      if (last && r[0] <= last[1]) last[1] = Math.max(last[1], r[1]);
      else out.push([r[0], r[1]]);
    }
    return out;
  };

  /** How one service matches `qws`, or null when a word matches nothing. */
  const score = (item, qws, typo) => {
    let tier = 0;
    const hits = [];
    for (const qw of qws) {
      let hit = null;
      for (const field of FIELDS) {
        hit = findWord(item[field], qw, typo);
        if (hit) {
          hit.field = field;
          break;
        }
      }
      if (!hit) return null;
      hit.query = qw;
      hits.push(hit);
      tier = Math.max(tier, FIELD_TIER[hit.field]);
    }
    const compact = qws.join("");
    const name = item.name[0].compact;
    if (typo) tier = TIER.typo;
    else if (
      name === compact || item.aliases.some((a) => a.compact === compact)
    ) tier = TIER.exact;
    else if (name.startsWith(compact)) tier = TIER.namePrefix;

    const nameHits = hits.filter((h) => h.field === "name");
    const marks = mergeRanges(nameHits.map((h) => {
      const length = h.typo ? h.query.length - 1 : h.query.length;
      return [h.word.start, prefixEnd(h.text.text, h.word, length)];
    }));
    let why = null;
    if (!nameHits.length) {
      const hidden = hits.find((h) =>
        h.field === "aliases" || h.field === "host"
      );
      if (hidden) {
        why = {
          field: hidden.field === "aliases" ? "alias" : "host",
          value: hidden.text.text,
        };
      }
    }
    return { tier, marks, why, hits };
  };

  const pass = (items, qws, typo) => {
    const found = [];
    items.forEach((item, index) => {
      const s = qws.length ? score(item, qws, typo) : null;
      if (s) found.push({ ...s, index });
    });
    return found.sort((a, b) => a.tier - b.tier || a.index - b.index);
  };

  /**
   * Ranks prepared services for `query`, best first.
   *
   * Returns { hits, correction }. Each hit has index (into `items`), tier,
   * marks ([start, end) ranges of the name to highlight) and why (an
   * { field, value } for a match through a field the card does not show,
   * else null). correction is null when the query matched as typed, else
   * { kind: "layout" | "typo", query } with the query it was read as.
   */
  const rank = (items, query) => {
    const qws = queryWords(query);
    let hits = pass(items, qws, false);
    if (hits.length || !qws.length) return { hits, correction: null };

    const swapped = swapLayout(query).trim();
    hits = pass(items, queryWords(swapped), false);
    if (hits.length) {
      return { hits, correction: { kind: "layout", query: swapped } };
    }

    hits = pass(items, qws, true);
    if (hits.length) {
      const typed = rawWords(query);
      const corrected = hits[0].hits
        .map((h, q) => h.typo ? h.word.original.toLowerCase() : typed[q])
        .join(" ");
      return { hits, correction: { kind: "typo", query: corrected } };
    }
    return { hits: [], correction: null };
  };

  return { prepare, rank, foldWord, swapLayout };
})();
