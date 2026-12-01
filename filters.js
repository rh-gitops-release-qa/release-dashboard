// Keep the GET form usable without JS. With JS, changing a chip updates the
// results in place. The server owns filtering, comparison and URL semantics.
(() => {
  if (!document.querySelector('.scenario-form')) return;
  document.documentElement.classList.add('live-filters');
  let pending;
  async function update(url) {
    pending?.abort();
    const request = pending = new AbortController();
    const status = document.querySelector('#filter-status');
    status.textContent = 'Updating results';
    try {
      const response = await fetch(url, {signal: request.signal});
      if (!response.ok) throw Error('Filter request failed');
      const page = new DOMParser().parseFromString(await response.text(), 'text/html');
      if (request.signal.aborted) return;
      const active = document.activeElement;
      const restore = active.closest('.scenario-form') ? {name: active.name, value: active.value, clear: active.matches('.clear-filters')} : null;
      for (const selector of ['.rc-nav', '.tabs', '#content']) {
        document.querySelector(selector).replaceWith(page.querySelector(selector));
      }
      if (url.href !== location.href) history.pushState(null, '', url);
      const form = document.querySelector('.scenario-form');
      if (restore) {
        const next = restore.clear ? form.querySelector('.clear-filters') : Array.from(form.elements).find(el => el.name === restore.name && el.value === restore.value);
        next?.focus({preventScroll:true});
      }
      status.textContent = 'Showing ' + form.querySelector('.filter-actions strong').textContent;
    } catch (err) {
      if (!request.signal.aborted) location.assign(url);
    }
  }
  function apply(form) {
    const url = new URL(location.href);
    url.search = new URLSearchParams(new FormData(form));
    url.hash = '';
    update(url);
  }
  document.addEventListener('change', e => {
    if (e.target.matches('.chip input')) apply(e.target.form);
  });
  document.addEventListener('submit', e => {
    if (e.target.matches('.scenario-form')) {e.preventDefault(); apply(e.target);}
  });
  document.addEventListener('click', e => {
    const clear = e.target.closest('.clear-filters');
    if (clear && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey) {
      e.preventDefault(); update(new URL(clear.href));
    }
  });
  window.addEventListener('popstate', () => {pending?.abort(); location.reload();});
})();
