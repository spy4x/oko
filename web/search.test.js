// Case table for web/search.js. Run: deno test web/ (CI step "matcher").
import "./search.js";

const { prepare, rank } = globalThis.okoSearch;

const services = [
  {
    name: "Grafana",
    aliases: ["dashboards", "дашборды"],
    product: "Grafana",
    host: "grafana",
    server: "Cloud",
  },
  {
    name: "Prometheus",
    aliases: ["metrics"],
    product: "Prometheus",
    host: "prom",
    server: "Cloud",
  },
  // No host: "gosuslugi" must find the name itself, through folding.
  {
    name: "ГосУслуги",
    description: "Public services portal",
    host: "www",
    server: "Bookmarks",
  },
  {
    name: "Тёмная тема",
    aliases: ["dark mode", "night theme"],
    server: "Settings",
  },
  {
    name: "Photo library",
    product: "Immich",
    host: "photos",
    server: "Home",
    description: "Photo backup",
  },
  {
    name: "Git service",
    product: "Gitea",
    host: "git",
    description: "Self-hosted Git",
    server: "Home",
  },
  { name: "Хабаровск", server: "Places" },
  { name: "Йога", server: "Places" },
  { name: "Café", server: "Places" },
];
const items = services.map(prepare);

/** The names of the hits for `query`, best first, and the correction. */
function search(query, list = items, raw = services) {
  const result = rank(list, query);
  return { names: result.hits.map((h) => raw[h.index].name), result };
}

function equal(actual, expected, what) {
  const a = JSON.stringify(actual);
  const e = JSON.stringify(expected);
  if (a !== e) throw new Error(`${what}: expected ${e}, got ${a}`);
}

const cases = [
  // [query, first name, correction kind or null]
  ["graf", "Grafana", null],
  ["gosuslugi", "ГосУслуги", null],
  ["госуслуги", "ГосУслуги", null],
  ["gosuslugy", "ГосУслуги", null],
  ["GosUslugi", "ГосУслуги", null],
  ["госуслу", "ГосУслуги", null],
  ["ujcecke", "ГосУслуги", "layout"],
  ["grafna", "Grafana", "typo"],
  ["темная", "Тёмная тема", null],
  ["dark", "Тёмная тема", null],
  ["khabarovsk", "Хабаровск", null],
  ["habarovsk", "Хабаровск", null],
  ["yoga", "Йога", null],
  ["joga", "Йога", null],
  ["cafe", "Café", null],
];
for (const [query, first, kind] of cases) {
  Deno.test(`"${query}" puts ${first} first${kind ? ` through the ${kind} pass` : ""}`, () => {
    const { names, result } = search(query);
    equal(names[0], first, "first hit");
    equal(result.correction?.kind ?? null, kind, "correction");
  });
}

Deno.test("every query word must start a word of some field", () => {
  equal(search("photo lib").names, ["Photo library"], "AND of word prefixes");
  equal(search("photo gitea").names, [], "no service has both");
  equal(search("hot").names, [], "a word's middle is no prefix");
});

Deno.test("words may match across fields", () => {
  equal(search("git home").names, ["Git service"], "name and server");
});

Deno.test("an exact name or alias beats a name prefix", () => {
  const raw = [{ name: "Graphite" }, { name: "Grafana dashboards" }, {
    name: "Metrics",
    aliases: ["graf"],
  }];
  equal(search("graf", raw.map(prepare), raw).names, [
    "Metrics",
    "Grafana dashboards",
  ], "order");
});

Deno.test("ranking: name prefix, word in name, product, host, description, server", () => {
  const raw = [
    { name: "Zeta", server: "Kilo" },
    { name: "Zeta", description: "kilo things" },
    { name: "Zeta", host: "kilo" },
    { name: "Zeta", product: "Kilo" },
    { name: "Big kilo" },
    { name: "Kilowatt" },
  ];
  equal(search("kilo", raw.map(prepare), raw).result.hits.map((h) => h.index), [
    5,
    4,
    3,
    2,
    1,
    0,
  ], "tiers");
});

Deno.test("ties keep config order", () => {
  const raw = [{ name: "Alpha one" }, { name: "Alpha two" }, {
    name: "Alpha three",
  }];
  equal(search("alpha", raw.map(prepare), raw).names, [
    "Alpha one",
    "Alpha two",
    "Alpha three",
  ], "order");
});

Deno.test("a query that matches as typed runs neither the layout nor the typo pass", () => {
  const raw = [{ name: "Dork" }, { name: "Dark" }, { name: "вфкл" }];
  const { names, result } = search("dark", raw.map(prepare), raw);
  equal(names, ["Dark"], "names");
  equal(result.correction, null, "correction");
});

Deno.test("the layout pass runs before the typo pass", () => {
  // "ujceckeub" is ГосУслуги typed on QWERTY keys, and one edit away from "ujceckeuz".
  const raw = [{ name: "ujceckeuz" }, { name: "ГосУслуги" }];
  const { names, result } = search("ujceckeub", raw.map(prepare), raw);
  equal(names, ["ГосУслуги"], "names");
  equal(
    result.correction,
    { kind: "layout", query: "госуслуги" },
    "correction",
  );
});

Deno.test("the typo pass names the word it read and skips short words", () => {
  equal(
    search("grafna").result.correction,
    { kind: "typo", query: "grafana" },
    "correction",
  );
  equal(search("gra").names.length > 0, true, "prefix still works");
  equal(search("grx").names, [], "no typo under 4 letters");
});

Deno.test("the typo pass reads two swapped letters", () => {
  equal(search("grfaana").names, ["Grafana"], "names");
  equal(
    search("grfaana").result.correction,
    { kind: "typo", query: "grafana" },
    "correction",
  );
});

Deno.test("an alias match says which alias, a name match marks the name prefix", () => {
  const prom = search("metrics").result.hits[0];
  equal(prom.why, { field: "alias", value: "metrics" }, "why");
  equal(prom.marks, [], "no name mark");
  const graf = search("graf").result.hits[0];
  equal(graf.why, null, "visible match needs no line");
  equal(graf.marks, [[0, 4]], "Graf marked");
  equal(search("nigh").result.hits[0].why, {
    field: "alias",
    value: "night theme",
  }, "second alias");
});

Deno.test("a host match says which host", () => {
  equal(
    search("prom").result.hits[0].why,
    null,
    "Prometheus name matches first",
  );
  const raw = [{ name: "Photo library", host: "photos" }, {
    name: "Notes",
    host: "trilium",
  }];
  equal(search("trili", raw.map(prepare), raw).result.hits[0].why, {
    field: "host",
    value: "trilium",
  }, "host");
});

Deno.test("marks map folded prefixes back to the name's own letters", () => {
  equal(search("gosus").result.hits[0].marks, [[0, 5]], "ГосУс");
  equal(
    search("photo lib").result.hits[0].marks,
    [[0, 5], [6, 9]],
    "Photo, lib",
  );
});

Deno.test("an empty query finds nothing and corrects nothing", () => {
  equal(rank(items, "   "), { hits: [], correction: null }, "empty");
});
