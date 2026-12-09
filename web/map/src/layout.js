import dagre from '@dagrejs/dagre';

export const NODE_W = 184;
export const NODE_H = 96;
export const COL_GAP = 30;
export const ROW_STEP = 132;
export const MAIN = 'main';
const PALETTE = 6;

export const versionId = (n) => 'v' + n;
export const stubId = (branch) => 'stub:' + branch;

// Узлы и рёбра без координат: версии, заглушки пустых веток, ребро от родителя к потомку.
export function buildGraph(tree) {
  const lanes = new Map([[MAIN, 0]]);
  for (const b of tree.branches) if (!lanes.has(b.name)) lanes.set(b.name, lanes.size);
  for (const v of tree.versions) if (!lanes.has(v.branch)) lanes.set(v.branch, lanes.size);
  const color = (branch) => (branch === MAIN ? 0 : 1 + ((lanes.get(branch) - 1) % PALETTE));
  const heads = new Set(tree.branches.filter((b) => b.head > 0).map((b) => b.head));
  const known = new Set(tree.versions.map((v) => v.n));

  const items = [];
  const edges = [];
  for (const v of [...tree.versions].sort((a, b) => a.n - b.n)) {
    const parent = known.has(v.parent) ? versionId(v.parent) : null;
    items.push({ id: versionId(v.n), kind: 'version', branch: v.branch, parent, version: v, head: heads.has(v.n), color: color(v.branch) });
    if (parent) edges.push({ id: 'e' + v.parent + '-' + v.n, source: parent, target: versionId(v.n), stub: false, color: color(v.branch) });
  }
  for (const b of tree.branches) {
    if (b.head > 0 || b.name === MAIN) continue;
    const parent = known.has(b.base) ? versionId(b.base) : null;
    items.push({ id: stubId(b.name), kind: 'stub', branch: b.name, parent, base: b.base, color: color(b.name) });
    if (parent) edges.push({ id: 'e' + b.base + '-' + stubId(b.name), source: parent, target: stubId(b.name), stub: true, color: color(b.name) });
  }
  return { items, edges, lanes };
}

// Колонку (время слева направо) считает dagre, ряд задаёт дорожка ветки: dagre сам не
// обещает ни прямой main, ни веток строго под ней. Внутри ветки версии идут цепочкой, то есть
// в разных колонках, а разные ветки лежат на разных дорожках, поэтому узлы не накладываются.
export function autoLayout(graph) {
  const g = new dagre.graphlib.Graph();
  g.setGraph({ rankdir: 'LR', ranksep: COL_GAP, nodesep: ROW_STEP - NODE_H });
  g.setDefaultEdgeLabel(() => ({}));
  for (const it of graph.items) g.setNode(it.id, { width: NODE_W, height: NODE_H });
  for (const e of graph.edges) g.setEdge(e.source, e.target);
  dagre.layout(g);

  const left = Math.min(...graph.items.map((it) => g.node(it.id).x));
  const pos = new Map();
  for (const it of graph.items) {
    pos.set(it.id, { x: Math.round(g.node(it.id).x - left), y: graph.lanes.get(it.branch) * ROW_STEP });
  }
  return pos;
}

const SLOT_STEP = 14;
const SLOT_ROOM = 112;

// Откуда ребро выходит из родителя. Продолжение своей ветки идёт из правого края. Ребро в другую
// ветку уходит вниз из своей точки на нижнем крае, иначе оно ложилось бы поверх продолжения ветки
// и перекрашивало его; чем ниже дорожка потомка, тем левее точка, поэтому такие рёбра не
// пересекаются. Если под родителем в его колонке стоит чужой узел, ребро вышло бы из-под него как
// будто от него, и тогда оно уходит вбок из отдельной точки правого края.
export function routeEdges(graph, auto) {
  const byId = new Map(graph.items.map((it) => [it.id, it]));
  const lane = (id) => graph.lanes.get(byId.get(id).branch);
  const down = new Map();
  for (const e of graph.edges) {
    const from = auto.get(e.source);
    const to = auto.get(e.target);
    if (lane(e.source) === lane(e.target)) {
      e.handle = 'main';
      continue;
    }
    const blocked = graph.items.some((it) => {
      const p = auto.get(it.id);
      return it.id !== e.source && p.x === from.x && p.y > from.y && p.y < to.y;
    });
    if (blocked || to.y <= from.y) {
      e.handle = 'side';
      continue;
    }
    if (!down.has(e.source)) down.set(e.source, []);
    down.get(e.source).push(e);
  }
  for (const it of graph.items) it.downs = [];
  for (const [source, list] of down) {
    list.sort((a, b) => lane(b.target) - lane(a.target));
    const step = Math.min(SLOT_STEP, SLOT_ROOM / list.length);
    list.forEach((e, i) => { e.handle = 'd' + i; });
    byId.get(source).downs = list.map((_e, i) => Math.round((i - (list.length - 1) / 2) * step));
  }
}

const overlaps = (a, b) => a.x < b.x + NODE_W && b.x < a.x + NODE_W && a.y < b.y + NODE_H && b.y < a.y + NODE_H;

// Сохранённая позиция сильнее автоматической. Узел без неё (версия, появившаяся после
// сохранения раскладки) встаёт от фактического места родителя на автоматическое смещение и
// уходит вниз на шаг ряда, пока место занято.
export function placeNodes(graph, auto, saved) {
  const pos = new Map();
  for (const it of graph.items) {
    const s = saved && saved[it.id];
    if (s && Number.isFinite(s.x) && Number.isFinite(s.y)) pos.set(it.id, { x: s.x, y: s.y });
  }
  for (const it of graph.items) {
    if (pos.has(it.id)) continue;
    const a = auto.get(it.id);
    const parent = it.parent && pos.get(it.parent);
    const p = parent
      ? { x: parent.x + a.x - auto.get(it.parent).x, y: parent.y + a.y - auto.get(it.parent).y }
      : { x: a.x, y: a.y };
    while ([...pos.values()].some((o) => overlaps(p, o))) p.y += ROW_STEP;
    pos.set(it.id, p);
  }
  return pos;
}
