// Theme: auto (system), light or dark, kept in localStorage under the same key by metacon and dbcon (same origin).
// Sets <html data-theme="light|dark"> and fires "themechange" on window. Needs no other code, but must run early.
(function () {
  var KEY = 'theme', root = document.documentElement, mq = window.matchMedia('(prefers-color-scheme: dark)');
  var modes = ['auto', 'light', 'dark'], icons = {auto: '◐', light: '☀', dark: '☾'}, btn;

  function get() {
    try { var v = localStorage.getItem(KEY); return v === 'light' || v === 'dark' ? v : 'auto'; } catch (e) { return 'auto'; } // Sandboxed pages have no storage.
  }

  function apply() {
    var m = get(), t = m === 'auto' ? (mq.matches ? 'dark' : 'light') : m;
    root.dataset.theme = t;
    root.dataset.themeMode = m;
    if (btn) { btn.textContent = icons[m]; btn.title = 'Theme: ' + m + (m === 'auto' ? ' (system)' : '') + ', click to change'; }
    window.dispatchEvent(new Event('themechange'));
  }

  function next() {
    var m = modes[(modes.indexOf(get()) + 1) % modes.length];
    try { m === 'auto' ? localStorage.removeItem(KEY) : localStorage.setItem(KEY, m); } catch (e) { /* Kept for this page only. */ }
    root.dataset.themeMode = m;
    apply();
  }

  function mount() {
    var s = document.createElement('style');
    s.textContent = '#theme-toggle{position:fixed;right:12px;bottom:12px;z-index:1000;width:32px;height:32px;padding:0;border-radius:50%;' +
      'font:16px/30px system-ui,sans-serif;text-align:center;cursor:pointer;opacity:.6;border:1px solid #bbb;background:#fff;color:#333}' +
      '#theme-toggle:hover{opacity:1}[data-theme=dark] #theme-toggle{background:#1d2227;color:#e4e7ea;border-color:#2b3138}' +
      '@media print{#theme-toggle{display:none}}';
    document.head.appendChild(s);
    btn = document.createElement('button');
    btn.id = 'theme-toggle';
    btn.type = 'button';
    btn.addEventListener('click', next);
    document.body.appendChild(btn);
    apply();
  }

  apply(); // Before the first paint, no flash of the wrong theme.
  mq.addEventListener('change', apply);
  window.addEventListener('storage', function (e) { if (e.key === KEY) apply(); }); // Other tabs.
  if (document.body) mount(); else document.addEventListener('DOMContentLoaded', mount);
})();
