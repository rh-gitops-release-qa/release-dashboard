(() => {
  'use strict';
  const pane = document.getElementById('log-pane');
  if (!pane) return;

  // The server renders native fragment targets for every displayed row. An
  // interior line of a collapsed range should land on its placeholder, too.
  let rangeTarget;
  function revealRange() {
    rangeTarget?.classList.remove('fragment-range');
    rangeTarget = null;
    const fragment = /^#L([1-9]\d*)$/.exec(location.hash);
    if (!fragment || document.getElementById(fragment[0].slice(1))) return;
    const line = Number(fragment[1]);
    for (const row of pane.querySelectorAll('.withheld')) {
      if (Number(row.id.slice(1)) < line && line <= Number(row.dataset.end)) {
        rangeTarget = row;
        row.classList.add('fragment-range');
        row.scrollIntoView({block: 'nearest'});
        break;
      }
    }
  }
  window.addEventListener('hashchange', revealRange);
  revealRange();

  const copyStatus = document.getElementById('copy-status');
  for (const button of pane.querySelectorAll('.copy-link')) button.hidden = false;
  pane.addEventListener('click', async event => {
    const button = event.target.closest('.copy-link');
    if (!button) return;
    const link = button.parentElement.querySelector('.line-link');
    try {
      await navigator.clipboard.writeText(link.href);
      copyStatus.textContent = `Copied permalink to line ${link.textContent}.`;
    } catch {
      link.focus();
      copyStatus.textContent = 'Clipboard unavailable. Use the line number’s context menu to copy its link address.';
    }
  });

  const controls = document.getElementById('find-controls');
  const query = document.getElementById('find-query');
  const status = document.getElementById('find-status');
  const previous = document.getElementById('find-prev');
  const next = document.getElementById('find-next');
  const lines = Array.from(pane.querySelectorAll('.line-text'), node => ({node, text: node.textContent}));
  let hits = [], total = 0, index = 0, occurrence = 0, active, pattern;

  function unmark() {
    if (active) active.node.textContent = active.text;
    active = null;
  }
  function show() {
    unmark();
    const hit = hits[index];
    active = hit.line;
    pattern.lastIndex = 0;
    let match;
    for (let i = 0; i <= occurrence; i++) match = pattern.exec(active.text);
    const mark = document.createElement('mark');
    mark.textContent = match[0];
    active.node.replaceChildren(active.text.slice(0, match.index), mark, active.text.slice(pattern.lastIndex));
    mark.scrollIntoView({block: 'nearest', inline: 'nearest'});
    status.textContent = `Match ${hit.before + occurrence + 1} of ${total} · Line ${active.node.parentElement.id.slice(1)}`;
  }
  function find() {
    unmark();
    hits = [];
    total = index = occurrence = 0;
    if (query.value) {
      // Escape all metacharacters; /iu case folding retains original offsets.
      pattern = new RegExp(query.value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'giu');
      for (const line of lines) {
        let count = 0;
        while (pattern.exec(line.text)) count++;
        if (count) hits.push({line, count, before: total});
        total += count;
      }
    }
    previous.disabled = next.disabled = total === 0;
    if (total) show();
    else status.textContent = query.value ? 'No matches in displayed lines.' : '';
  }
  function move(step) {
    if (!total) return;
    occurrence += step;
    if (occurrence >= hits[index].count) {
      index = (index + 1) % hits.length;
      occurrence = 0;
    } else if (occurrence < 0) {
      index = (index + hits.length - 1) % hits.length;
      occurrence = hits[index].count - 1;
    }
    show();
  }
  query.addEventListener('input', find);
  query.addEventListener('keydown', event => {
    if (event.isComposing) return;
    if (event.key === 'Enter') {
      event.preventDefault();
      move(event.shiftKey ? -1 : 1);
    } else if (event.key === 'Escape') {
      event.preventDefault();
      query.value = '';
      find();
    }
  });
  previous.addEventListener('click', () => move(-1));
  next.addEventListener('click', () => move(1));
  controls.hidden = false;
  window.addEventListener('pagehide', () => {
    query.value = '';
    pattern = null;
    find();
  });
})();
