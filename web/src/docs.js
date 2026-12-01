// Willow reference documentation: page behaviour (search, theme menu,
// navigation drawer, section tracking, copy). Plain JavaScript; every page reads fine without it.

import {initMenus, initThemeChoices} from './menu.js';

// Where the reference is served: /docs/ on a Willow server, and below the
// site's own path when it is a static site that is not at the root of its
// host. This script is always at assets/docs.js under it.
const docsRoot = new URL('..', document.currentScript.src).pathname;

const $ = (sel, root = document) => root.querySelector(sel);
const $$ = (sel, root = document) => [...root.querySelectorAll(sel)];

function toast(message) {
  const t = document.createElement('div');
  t.className = 'toast';
  t.setAttribute('role', 'status');
  t.textContent = message;
  document.body.append(t);
  setTimeout(() => t.remove(), 2500);
}

// ---------------------------------------------------------------- search

function initSearch() {
  const input = $('#search');
  const list = $('#search-results');
  const status = $('#search-status');
  if (!input || !list) return;
  const form = input.form;
  const icons = $('#result-icons')?.content;
  let index = null;
  let active = -1;
  let seq = 0; // increases on every query and close, so late results are dropped
  const load = () => index
    ? Promise.resolve(index)
    : fetch(docsRoot + 'search.json').then((r) => r.json()).then((d) => (index = d));

  const score = (e, q) => {
    const n = e.name.toLowerCase(), l = e.label.toLowerCase(), s = e.summary.toLowerCase();
    if (l === q || n === q) return 0;
    if (l.startsWith(q) || n.replace(/^[a-z]+-/, '').startsWith(q)) return 1;
    if (n.includes(q) || l.includes(q)) return 2;
    if (s.includes(q)) return 3;
    return -1;
  };

  const options = () => $$('[role="option"]', list);
  const setActive = (i) => {
    const opts = options();
    opts.forEach((o, j) => o.setAttribute('aria-selected', String(j === i)));
    active = i;
    if (i >= 0 && opts[i]) {
      input.setAttribute('aria-activedescendant', opts[i].id);
      opts[i].scrollIntoView({block: 'nearest'});
    } else {
      input.removeAttribute('aria-activedescendant');
    }
  };
  // The status region stays in the page (visually hidden while empty) so
  // its first message is announced.
  const say = (msg) => { if (status) status.textContent = msg; };
  const close = () => {
    seq++;
    list.hidden = true;
    list.replaceChildren();
    say('');
    input.setAttribute('aria-expanded', 'false');
    setActive(-1);
  };

  const show = (q, hits) => {
    list.replaceChildren();
    hits.slice(0, 8).forEach((e, i) => {
      const li = document.createElement('li');
      li.id = 'search-option-' + i;
      li.setAttribute('role', 'option');
      const a = document.createElement('a');
      a.href = docsRoot + e.name;
      a.tabIndex = -1;
      const icon = icons?.children[e.kind === 'guide' ? 1 : 0]?.cloneNode(true);
      if (icon) { icon.setAttribute('aria-hidden', 'true'); a.append(icon); }
      const text = document.createElement('span');
      text.className = 'text';
      const name = document.createElement('span');
      name.className = 'name';
      name.textContent = e.name;
      const sum = document.createElement('span');
      sum.className = 'summary';
      sum.textContent = e.summary;
      text.append(name, sum);
      a.append(text);
      li.append(a);
      list.append(li);
    });
    list.hidden = !hits.length;
    input.setAttribute('aria-expanded', String(hits.length > 0));
    say(hits.length ? '' : `No pages match “${q}”. Try a command name, such as commit or lock.`);
    setActive(hits.length ? 0 : -1);
  };

  const run = () => {
    const q = input.value.trim().toLowerCase();
    if (!q) { close(); return; }
    const mine = ++seq;
    load().then((d) => {
      if (mine !== seq) return; // a newer query or a close came first
      const hits = d.map((e) => [score(e, q), e])
        .filter((x) => x[0] >= 0)
        .sort((a, b) => a[0] - b[0] || a[1].name.localeCompare(b[1].name))
        .map((x) => x[1]);
      show(q, hits);
    }).catch(() => {
      if (mine === seq) say('Search is not available. Browse the topics instead.');
    });
  };

  form.addEventListener('submit', (e) => {
    e.preventDefault();
    const opt = !list.hidden && options()[active];
    if (opt) location.href = $('a', opt).href;
  });
  input.addEventListener('input', run);
  input.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      if (list.hidden) { run(); return; } // reopen for the current query
      const n = options().length;
      if (!n) return;
      if (active < 0) setActive(e.key === 'ArrowDown' ? 0 : n - 1);
      else setActive((active + (e.key === 'ArrowDown' ? 1 : n - 1)) % n);
    } else if (e.key === 'Escape') {
      // Keep the query: the browser's own Escape would clear a search field.
      e.preventDefault();
      if (!list.hidden || status?.textContent) close();
      else input.blur();
    }
  });
  list.addEventListener('mousemove', (e) => {
    const opt = e.target.closest('[role="option"]');
    if (opt) setActive(options().indexOf(opt));
  });
  // Keep focus in the field while a result is clicked, so focusout does not
  // close the list before the click lands.
  list.addEventListener('mousedown', (e) => e.preventDefault());
  form.addEventListener('focusout', (e) => {
    if (!form.contains(e.relatedTarget)) close();
  });
  document.addEventListener('click', (e) => {
    if (!e.target.closest('.search')) close();
  });
  document.addEventListener('keydown', (e) => {
    if (e.key !== '/' || e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.target.closest?.('input, textarea, [contenteditable]')) return;
    e.preventDefault();
    input.focus();
  });
}

// ---------------------------------------------------------------- drawer

function initDrawer() {
  const button = $('#drawer-button');
  const drawer = $('#drawer');
  const scrim = $('#scrim');
  if (!button || !drawer || !scrim) return;
  const modal = matchMedia('(max-width: 1023px)');
  const isOpen = () => drawer.classList.contains('open');
  const setOpen = (open, refocus = true) => {
    drawer.classList.toggle('open', open);
    scrim.hidden = !open;
    button.setAttribute('aria-expanded', String(open));
    // Everything outside the drawer is inert while it is open, so focus stays in it.
    for (const el of $$('.skip, .topbar, #main')) el.inert = open;
    document.body.classList.toggle('drawer-open', open);
    if (open) ($('[aria-current="page"]', drawer) || $('a', drawer))?.focus();
    else if (refocus && modal.matches) button.focus();
  };
  button.addEventListener('click', () => setOpen(!isOpen()));
  scrim.addEventListener('click', () => setOpen(false));
  $('#drawer-close')?.addEventListener('click', () => setOpen(false));
  document.addEventListener('keydown', (e) => {
    if (!isOpen()) return;
    if (e.key === 'Escape') { setOpen(false); return; }
    if (e.key !== 'Tab') return;
    // Focus wraps from the last link to the first and back, as in a dialog.
    const links = $$('a, button', drawer).filter((a) => a.getClientRects().length); // visible ones only
    const first = links[0], last = links.at(-1);
    if (!first) return;
    if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  });
  // Following a link closes the drawer, so a link to a section of the
  // current page lands on a usable page.
  drawer.addEventListener('click', (e) => { if (isOpen() && e.target.closest('a')) setOpen(false, false); });
  modal.addEventListener('change', () => { if (isOpen()) setOpen(false); });
  // Keep the current page in view in a long drawer, scrolling the drawer only.
  const cur = $('[aria-current="page"]', drawer);
  if (cur) drawer.scrollTop = cur.offsetTop - (drawer.clientHeight - cur.offsetHeight) / 2;
}

// ---------------------------------------------------------------- sections

// Highlights the section being read in "On this page".
function initSections() {
  const links = $$('.toc a, .toc-chips a');
  if (!links.length) return;
  const heads = $$('.man-page h2[id]');
  const mark = (id) => {
    for (const a of links) {
      if (a.getAttribute('href') === '#' + id) a.setAttribute('aria-current', 'location');
      else a.removeAttribute('aria-current');
    }
  };
  // A section named in the URL stays marked until the reader scrolls (or its
  // heading leaves the screen), so a link to a heading that cannot reach the
  // top (a short page, the end of a page) still marks that heading.
  let pinned = null;
  const pin = () => {
    let id = '';
    try { id = decodeURIComponent(location.hash.slice(1)); } catch (e) { /* malformed hash */ }
    pinned = heads.some((h) => h.id === id) ? id : null;
  };
  const unpin = () => { if (pinned) { pinned = null; update(); } };
  let ticking = false;
  const update = () => {
    ticking = false;
    if (pinned) {
      // However the page moved (including a dragged scrollbar), a pinned
      // heading that has left the screen no longer decides.
      const r = document.getElementById(pinned).getBoundingClientRect();
      if (r.bottom > 0 && r.top < innerHeight) { mark(pinned); return; }
      pinned = null;
    }
    // The current section is the last heading above a line a third of the
    // way down the viewport; scrolled to the very bottom it is the last one.
    const line = innerHeight / 3;
    let id = heads[0]?.id;
    for (const h of heads) if (h.getBoundingClientRect().top <= line) id = h.id;
    if (scrollY > 0 && innerHeight + scrollY >= document.documentElement.scrollHeight - 2) id = heads.at(-1)?.id;
    mark(id);
  };
  addEventListener('scroll', () => {
    if (!ticking) { ticking = true; requestAnimationFrame(update); }
  }, {passive: true});
  addEventListener('hashchange', () => { pin(); update(); });
  // Clicking the link for the section already in the URL fires no hashchange.
  for (const a of links) a.addEventListener('click', () => setTimeout(() => { pin(); update(); }));
  // Scrolling inside the drawer or the rail does not move the page, but only
  // when that panel can scroll; otherwise the page takes the scroll.
  const own = (t) => { const b = t.closest?.('#drawer, .toc'); return !!b && b.scrollHeight > b.clientHeight; };
  const pageScroll = (e) => { if (!own(e.target)) unpin(); };
  addEventListener('wheel', pageScroll, {passive: true});
  addEventListener('touchmove', pageScroll, {passive: true});
  addEventListener('keydown', (e) => {
    if (e.defaultPrevented || !/^(Page(Up|Down)|Arrow(Up|Down)|Home|End| )$/.test(e.key)) return; // a menu or the search list used it
    if (e.target.closest?.('input, textarea, [contenteditable]') || own(e.target)) return;
    if (e.key === ' ' && e.target.closest?.('button, summary')) return; // Space activates these
    unpin();
  });
  // On load the browser has not yet scrolled to the fragment, so a pinned
  // heading may still be below the fold: mark it without checking, then check
  // again once loading (and any restored scroll position) has settled.
  pin();
  if (pinned) mark(pinned);
  else update();
  addEventListener('load', () => requestAnimationFrame(update));
}

// ---------------------------------------------------------------- copy

// Examples copy only their commands (the server marks them, with any "\"
// continuation lines, as .line-cmd), without the "$ " prompt or the output
// shown under them. Blocks without a prompt are copied whole.
function initCopy() {
  document.addEventListener('click', async (e) => {
    const btn = e.target.closest('[data-copy-code]');
    if (!btn) return;
    const block = btn.closest('.code-block');
    const commands = $$('.line-cmd', block).map((l) => l.textContent);
    const count = $$('.prompt', block).length;
    const text = commands.length ? commands.join('\n') : ($('pre', block)?.textContent ?? '').replace(/\n$/, '');
    try {
      await navigator.clipboard.writeText(text);
      toast(count > 1 ? 'Commands copied' : count ? 'Command copied' : 'Copied');
    } catch (err) {
      toast('Copying is blocked here. Select the text and copy it instead.');
    }
  });
}

document.addEventListener('DOMContentLoaded', () => {
  initMenus();
  initThemeChoices('willow-docs-theme');
  initSearch();
  initDrawer();
  initSections();
  initCopy();
});
