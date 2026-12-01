// Applies the saved docs theme before first paint. No saved choice follows the OS.
try {
  const t = localStorage.getItem('willow-docs-theme');
  if (t === 'light' || t === 'dark') document.documentElement.dataset.theme = t;
} catch (e) { /* storage blocked: follow the OS */ }
