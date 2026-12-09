// Карта версий прототипа: версии и ветки на холсте React Flow. Один бандл на два места:
// вьюер монтирует его по кнопке через window.ProtoMap.mount, страница админки — корнем с
// атрибутом data-proto-map. Дерево берётся из GET /p/{token}/versions.
//
// Вьюер живёт под CSP style-src 'self': тег <style> и dangerouslySetInnerHTML здесь запрещены,
// стили только в map.css и через style-пропсы React (они идут через CSSOM).
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { createRoot } from 'react-dom/client';
import {
  Background, Controls, Handle, MiniMap, Position, ReactFlow, ReactFlowProvider, useNodesState, useReactFlow,
} from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import './map.css';
import { NODE_H, NODE_W, autoLayout, buildGraph, placeNodes, routeEdges } from './layout.js';

const FIT = { padding: 0.05, minZoom: 0.2, maxZoom: 1 };
const EDGE_PAD = 24;
const BRANCH_RULE = 'латиница в нижнем регистре, цифры, дефис и подчёркивание; до 32 символов';
const ARIA = {
  'controls.ariaLabel': 'Масштаб карты',
  'controls.zoomIn.ariaLabel': 'Приблизить',
  'controls.zoomOut.ariaLabel': 'Отдалить',
  'controls.fitView.ariaLabel': 'Вписать всё',
  'minimap.ariaLabel': 'Мини-карта',
  'node.a11yDescription.default': 'Enter или пробел открывают версию в панели, стрелки двигают узел.',
};

const storageKey = (token) => 'proto:map:' + token;

function readSaved(token) {
  try { return JSON.parse(localStorage.getItem(storageKey(token)) || 'null'); } catch (e) { return null; }
}
function writeSaved(token, nodes) {
  const all = {};
  for (const n of nodes) all[n.id] = { x: n.position.x, y: n.position.y };
  try { localStorage.setItem(storageKey(token), JSON.stringify(all)); } catch (e) { /* приватный режим */ }
}
function dropSaved(token) {
  try { localStorage.removeItem(storageKey(token)); } catch (e) { /* приватный режим */ }
}

// На карточке дата короткая, а у узла с обеими отметками — без времени: иначе строка не помещается.
function when(iso, form) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const date = d.toLocaleDateString('ru-RU', form ? { day: '2-digit', month: '2-digit' } : { day: '2-digit', month: '2-digit', year: 'numeric' });
  return form === 'day' ? date : date + ' ' + d.toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit' });
}

function VersionNode({ data, selected }) {
  const v = data.version;
  return (
    <div
      className={'pm-node' + (selected ? ' is-selected' : '') + (data.current ? ' is-current' : '')}
      data-n={v.n} data-branch={v.branch} data-head={String(data.head)} data-current={String(data.current)}
    >
      <Handle type="target" position={Position.Left} isConnectable={false} />
      <div className="pm-node-top">
        <span className="pm-vn">v{v.n}</span>
        <span className={'pm-chip pm-c' + data.color}>{v.branch}</span>
        <span className={'pm-count' + (v.open_comments ? '' : ' pm-dim')} title="Открытых комментариев">{v.open_comments} откр.</span>
      </div>
      <div className={'pm-note' + (v.note ? '' : ' pm-dim')}>{v.note || 'без заметки'}</div>
      <div className="pm-node-foot">
        <span className="pm-date">{when(v.created_at, data.head && data.current ? 'day' : 'short')}</span>
        {data.head && <span className="pm-mark">голова</span>}
        {data.current && <span className="pm-mark pm-mark-now">открыта</span>}
      </div>
      <Handle id="main" type="source" position={Position.Right} isConnectable={false} />
      <Handle id="side" className="pm-handle-side" type="source" position={Position.Right} isConnectable={false} />
      {data.downs.map((dx, i) => (
        <Handle key={i} id={'d' + i} type="source" position={Position.Bottom} isConnectable={false} style={{ left: `calc(50% + ${dx}px)` }} />
      ))}
    </div>
  );
}

function StubNode({ data }) {
  return (
    <div className="pm-stub" data-branch={data.branch}>
      <Handle type="target" position={Position.Left} isConnectable={false} />
      <span className={'pm-chip pm-c' + data.color}>{data.branch}</span>
      <span className="pm-stub-text">версий пока нет</span>
    </div>
  );
}

const nodeTypes = { version: VersionNode, stub: StubNode };

function toNodes(graph, pos, current, selectedId) {
  return graph.items.map((it) => {
    const base = { id: it.id, position: pos.get(it.id), width: NODE_W, height: NODE_H };
    if (it.kind === 'stub') {
      return { ...base, type: 'stub', selectable: false, focusable: false, data: { branch: it.branch, color: it.color } };
    }
    return {
      ...base, type: 'version', selected: it.id === selectedId,
      ariaLabel: 'Версия v' + it.version.n + ', ветка ' + it.branch,
      data: { version: it.version, head: it.head, color: it.color, current: it.version.n === current, downs: it.downs },
    };
  });
}

function toEdges(graph) {
  return graph.edges.map((e) => ({
    id: e.id, source: e.source, sourceHandle: e.handle, target: e.target, type: 'smoothstep', focusable: false, selectable: false,
    className: (e.stub ? 'pm-edge-stub' : 'pm-edge') + ' pm-c' + e.color,
  }));
}

function ForkForm({ slug, from, onDone }) {
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  const submit = async (e) => {
    e.preventDefault();
    const form = e.currentTarget;
    const name = new FormData(form).get('name').trim();
    if (!name) return;
    setBusy(true);
    setError('');
    try {
      // Обработчик формы админки на успех отвечает 303 на список: идти по нему незачем.
      const res = await fetch('/admin/protos/' + encodeURIComponent(slug) + '/branches', {
        method: 'POST', body: new URLSearchParams({ name, from: String(from) }), redirect: 'manual',
      });
      if (res.type === 'opaqueredirect' || res.ok) {
        form.reset();
        await onDone();
      } else {
        setError((await res.text()).trim() || 'Сервер ответил ' + res.status);
      }
    } catch (err) {
      setError('Не удалось отправить: ' + err.message);
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="pm-fork" onSubmit={submit}>
      <label className="pm-label" htmlFor="pm-fork-name">Новая ветка от v{from}</label>
      <div className="pm-fork-row">
        <input
          id="pm-fork-name" name="name" required maxLength={32} pattern="[a-z0-9][a-z0-9_\-]{0,31}"
          title={BRANCH_RULE} placeholder="имя ветки" autoComplete="off"
          aria-describedby={error ? 'pm-fork-error' : undefined} aria-invalid={error ? 'true' : undefined}
        />
        <button type="submit" className="pm-btn" data-act="fork" disabled={busy}>Ответвить отсюда</button>
      </div>
      {error && <p className="pm-fork-error" id="pm-fork-error" role="alert">{error}</p>}
    </form>
  );
}

function VersionPanel({ opts, version, color, onClose, onForked }) {
  const src = opts.contentOrigin + '/c/' + opts.token + '/v' + version.n + '/index.html?preview=1';
  const href = '/p/' + opts.token + '?v=' + version.n;
  const viewer = opts.mode === 'viewer';
  const open = (e) => {
    if (!viewer || !opts.onOpenVersion) return;
    e.preventDefault();
    opts.onOpenVersion(version.n);
  };
  return (
    <aside className="pm-panel" data-n={version.n} aria-label={'Версия v' + version.n}>
      <div className="pm-panel-head">
        <span className="pm-panel-title">v{version.n}</span>
        <span className={'pm-chip pm-c' + color} data-field="branch">{version.branch}</span>
        <button type="button" className="pm-icon" data-act="panel-close" aria-label="Закрыть панель версии" onClick={onClose}>&times;</button>
      </div>
      <div className={'pm-shot ' + (opts.platform === 'mobile' ? 'mobile' : 'web')}>
        <iframe
          key={version.n} className="pm-preview" src={src} sandbox="allow-scripts" tabIndex={-1}
          aria-hidden="true" title={'Превью v' + version.n}
        />
      </div>
      <dl className="pm-facts">
        <div><dt>Родитель</dt><dd data-field="parent">{version.parent ? 'v' + version.parent : 'нет, первая версия'}</dd></div>
        <div><dt>Дата</dt><dd data-field="date">{when(version.created_at)}</dd></div>
        <div><dt>Открытых комментариев</dt><dd data-field="comments">{version.open_comments}</dd></div>
      </dl>
      <p className={'pm-full-note' + (version.note ? '' : ' pm-dim')} data-field="note">{version.note || 'Заметки у версии нет.'}</p>
      <a
        className="pm-btn pm-btn-primary" data-act="open" href={href} onClick={open}
        target={viewer ? undefined : '_blank'} rel={viewer ? undefined : 'noopener'}
      >Открыть версию</a>
      {opts.mode === 'admin' && opts.slug && <ForkForm slug={opts.slug} from={version.n} onDone={onForked} />}
    </aside>
  );
}

function VersionMap({ opts }) {
  const rf = useReactFlow();
  const wrap = useRef(null);
  const dragFrom = useRef(null);
  const [graph, setGraph] = useState(null);
  const [failed, setFailed] = useState(false);
  const [nodes, setNodes, onNodesChange] = useNodesState([]);
  const current = Number(opts.current) || 0;

  const selected = nodes.find((n) => n.selected && n.type === 'version') || null;
  const selectedId = selected ? selected.id : null;
  const selectedRef = useRef(null);
  selectedRef.current = selectedId;

  const load = useCallback(async () => {
    try {
      const res = await fetch('/p/' + opts.token + '/versions');
      if (!res.ok) throw new Error(String(res.status));
      const data = await res.json();
      const g = buildGraph({ versions: data.versions || [], branches: data.branches || [] });
      const auto = autoLayout(g);
      routeEdges(g, auto);
      const pos = placeNodes(g, auto, readSaved(opts.token));
      setGraph(g);
      setNodes(toNodes(g, pos, current, selectedRef.current));
      setFailed(false);
    } catch (e) {
      setFailed(true);
    }
  }, [opts.token, current, setNodes]);

  useEffect(() => { load(); }, [load]);

  const edges = useMemo(() => (graph ? toEdges(graph) : []), [graph]);

  const deselect = useCallback(() => {
    setNodes((list) => list.map((n) => (n.selected ? { ...n, selected: false } : n)));
  }, [setNodes]);

  // Во вьюере Esc закрывает карту целиком, в админке — только панель версии.
  useEffect(() => {
    const onKey = (e) => {
      if (e.key !== 'Escape') return;
      if (opts.mode === 'viewer' && opts.onClose) opts.onClose();
      else deselect();
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [opts, deselect]);

  const selectedInView = useCallback(() => {
    const el = wrap.current;
    const node = selectedRef.current && rf.getNode(selectedRef.current);
    if (!el || !node) return;
    const { x, y, zoom } = rf.getViewport();
    const shift = (start, size, room) => {
      if (start + size > room - EDGE_PAD) return Math.min(room - EDGE_PAD - size, start) - start;
      return start < EDGE_PAD ? EDGE_PAD - start : 0;
    };
    const dx = shift(node.position.x * zoom + x, NODE_W * zoom, el.clientWidth);
    const dy = shift(node.position.y * zoom + y, NODE_H * zoom, el.clientHeight);
    if (dx || dy) rf.setViewport({ x: x + dx, y: y + dy, zoom });
  }, [rf]);

  // Панель версии отнимает у холста место. Дерево остаётся по центру того, что осталось, а
  // выбранный узел не уходит за край.
  useEffect(() => {
    const el = wrap.current;
    let size = null;
    const ro = new ResizeObserver(() => {
      const next = { w: el.clientWidth, h: el.clientHeight };
      if (size && (size.w !== next.w || size.h !== next.h)) {
        const { x, y, zoom } = rf.getViewport();
        rf.setViewport({ x: x + (next.w - size.w) / 2, y: y + (next.h - size.h) / 2, zoom });
        selectedInView();
      }
      size = next;
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, [rf, selectedInView]);

  useEffect(() => {
    if (!selectedId) return undefined;
    const frame = requestAnimationFrame(selectedInView);
    return () => cancelAnimationFrame(frame);
  }, [selectedId, selectedInView]);

  const onDragStart = (_e, node) => { dragFrom.current = { ...node.position }; };
  const onDragStop = (_e, node) => {
    const from = dragFrom.current;
    dragFrom.current = null;
    if (from && from.x === node.position.x && from.y === node.position.y) return;
    writeSaved(opts.token, rf.getNodes());
  };

  const reset = () => {
    if (!graph) return;
    dropSaved(opts.token);
    setNodes(toNodes(graph, placeNodes(graph, autoLayout(graph), null), current, selectedRef.current));
    requestAnimationFrame(() => rf.fitView(FIT));
  };

  const versions = graph ? graph.items.filter((it) => it.kind === 'version').length : 0;
  const branches = graph ? graph.lanes.size : 0;

  return (
    <div className={'pm-root pm-' + opts.mode}>
      <div className="pm-canvas" ref={wrap}>
        <div className="pm-bar">
          <span className="pm-title">
            <span className="pm-title-kind">Карта версий</span>
            {opts.title && <span className="pm-title-name">{opts.title}</span>}
          </span>
          {graph && <span className="pm-sub">версий {versions}, веток {branches}</span>}
          <span className="pm-bar-space" />
          <button type="button" className="pm-btn" data-act="reset" onClick={reset}>Сбросить раскладку</button>
          {opts.onClose && (
            <button type="button" className="pm-icon" data-act="close" aria-label="Закрыть карту версий" onClick={opts.onClose}>&times;</button>
          )}
        </div>
        {failed && <p className="pm-state" role="alert">Не удалось загрузить дерево версий. <button type="button" className="pm-btn" onClick={load}>Повторить</button></p>}
        {!failed && !graph && <p className="pm-state">Загружаю дерево версий…</p>}
        {graph && (
          <ReactFlow
            nodes={nodes} edges={edges} nodeTypes={nodeTypes} onNodesChange={onNodesChange}
            onNodeDragStart={onDragStart} onNodeDragStop={onDragStop}
            colorMode="dark" fitView fitViewOptions={FIT} minZoom={0.2} maxZoom={2}
            nodesConnectable={false} selectNodesOnDrag={false} deleteKeyCode={null}
            multiSelectionKeyCode={null} selectionKeyCode={null} ariaLabelConfig={ARIA}
          >
            <Background gap={24} />
            <Controls showInteractive={false} fitViewOptions={FIT} />
            <MiniMap pannable zoomable className="pm-minimap" />
          </ReactFlow>
        )}
      </div>
      {selected && (
        <VersionPanel
          opts={opts} version={selected.data.version} color={selected.data.color}
          onClose={deselect} onForked={load}
        />
      )}
    </div>
  );
}

function mount(el, opts) {
  const root = createRoot(el);
  root.render(<ReactFlowProvider><VersionMap opts={opts} /></ReactFlowProvider>);
  return { unmount: () => root.unmount() };
}

function mountDeclared() {
  for (const el of document.querySelectorAll('[data-proto-map]')) {
    const d = el.dataset;
    mount(el, {
      mode: d.mode || 'admin', token: d.token, slug: d.slug, current: d.current, platform: d.platform,
      contentOrigin: d.contentOrigin || location.origin, title: d.title,
    });
  }
}

window.ProtoMap = { mount };
if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', mountDeclared);
else mountDeclared();
