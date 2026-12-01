// Dropdowns and menus of the reference docs (docs.js). A dropdown is a native <details class="dropdown">: it closes on
// a click outside it, and Escape closes it and returns focus to its button.
//
// A dropdown whose panel has role="menu" is also a WAI-ARIA menu button:
// opening it focuses the first item (ArrowDown or ArrowUp on the button opens
// it at the first or last item); Up and Down move between items and wrap;
// Home and End go to the first and last; Tab moves on and closes it, and
// Shift+Tab closes it and returns to the button; choosing an item closes it. Only the focused item is reachable, by these keys
// rather than Tab (roving focus).

const ITEM = '[role="menuitem"], [role="menuitemradio"]';
const items = (menu) => [...menu.querySelectorAll(ITEM)].filter((el) => !el.disabled && el.getClientRects().length);

function close(d, refocus) {
  d.open = false;
  if (refocus) d.querySelector('summary')?.focus();
}

function initMenu(d, menu) {
  const button = d.querySelector('summary');
  for (const it of menu.querySelectorAll(ITEM)) it.tabIndex = -1;
  let start = 'first';
  // The toggle event comes a moment after the menu opens; a key pressed in
  // that moment may already have put focus on an item, which it keeps.
  d.addEventListener('toggle', () => {
    if (d.open && !menu.contains(document.activeElement)) {
      const list = items(menu);
      (start === 'last' ? list.at(-1) : list[0])?.focus();
    }
    start = 'first';
  });
  button.addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
    e.preventDefault();
    start = e.key === 'ArrowUp' ? 'last' : 'first';
    if (!d.open) { d.open = true; return; }
    const list = items(menu);
    (start === 'last' ? list.at(-1) : list[0])?.focus();
    start = 'first';
  });
  menu.addEventListener('keydown', (e) => {
    const list = items(menu);
    const i = list.indexOf(document.activeElement);
    let next;
    if (e.key === 'ArrowDown') next = list[(i + 1) % list.length];
    else if (e.key === 'ArrowUp') next = list[(i - 1 + list.length) % list.length];
    else if (e.key === 'Home') next = list[0];
    else if (e.key === 'End') next = list.at(-1);
    else if (e.key === 'Tab') {
      // Close onto the button: Shift+Tab stays there, and a plain Tab then
      // moves on from it, even when nothing follows (focus leaves the page).
      if (e.shiftKey) e.preventDefault();
      close(d, true);
      return;
    }
    else return;
    e.preventDefault();
    next?.focus();
  });
  // Choosing an item closes the menu once the item has done its work (a
  // link or a submit button still navigates; a dialog opener moves focus to
  // its dialog, so focus returns to the button only if it was in the menu).
  menu.addEventListener('click', (e) => {
    if (!e.target.closest(ITEM)) return;
    setTimeout(() => {
      const had = d.contains(document.activeElement) || document.activeElement === document.body;
      if (d.open) close(d, had);
    });
  });
  // Focus moving elsewhere (Shift+Tab past the button, a click on another
  // control, a shortcut such as / for search) closes it. A click that focuses nothing is left to the
  // outside-click rule, so a press on an item that does not take focus
  // (Safari) cannot close the menu before the click lands.
  d.addEventListener('focusout', (e) => {
    if (d.open && e.relatedTarget && !d.contains(e.relatedTarget)) close(d, false);
  });
}

export function initMenus() {
  for (const d of document.querySelectorAll('details.dropdown')) {
    const menu = d.querySelector('[role="menu"]');
    if (menu) initMenu(d, menu);
  }
  document.addEventListener('click', (e) => {
    for (const d of document.querySelectorAll('details.dropdown[open]')) {
      if (!d.contains(e.target)) close(d, false);
    }
  });
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    for (const d of document.querySelectorAll('details.dropdown[open]')) close(d, d.contains(document.activeElement));
  });
}

// Theme choices are menuitemradio buttons with data-theme-choice="system",
// "light" or "dark"; the choice is kept in localStorage under key, and the
// page's theme.js applies it before first paint.
function markTheme() {
  const current = document.documentElement.dataset.theme || 'system';
  for (const b of document.querySelectorAll('[data-theme-choice]')) b.setAttribute('aria-checked', String(b.dataset.themeChoice === current));
}

export function initThemeChoices(key) {
  document.addEventListener('click', (e) => {
    const b = e.target.closest('[data-theme-choice]');
    if (!b) return;
    const choice = b.dataset.themeChoice;
    try {
      if (choice === 'system') localStorage.removeItem(key);
      else localStorage.setItem(key, choice);
    } catch (err) { /* storage blocked */ }
    if (choice === 'system') delete document.documentElement.dataset.theme;
    else document.documentElement.dataset.theme = choice;
    markTheme();
  });
  markTheme();
}
