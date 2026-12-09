// «Публикует версии» без доступа к прототипу не бывает: две отметки строки держатся вместе.
document.addEventListener('change', (e) => {
  const row = e.target.closest('.check-row');
  if (!row) return;
  const view = row.querySelector('input[name="proto"]');
  const publish = row.querySelector('input[name="publish"]');
  if (e.target === publish && publish.checked) view.checked = true;
  if (e.target === view && !view.checked) publish.checked = false;
});

(() => {
  const card = document.getElementById('cred');
  if (!card) return;
  const value = (key) => card.querySelector('[data-cred="' + key + '"]');
  const text = (key) => value(key).textContent;
  const timers = new WeakMap();

  const flash = (btn, label, cls) => {
    if (!btn.dataset.label) btn.dataset.label = btn.textContent;
    clearTimeout(timers.get(btn));
    btn.textContent = label;
    btn.classList.toggle('done', cls === 'done');
    timers.set(btn, setTimeout(() => {
      btn.textContent = btn.dataset.label;
      btn.classList.remove('done');
    }, 2000));
  };

  // Без буфера обмена (http не с localhost, запрет в браузере) значение остаётся выделенным:
  // скопировать его можно руками.
  const select = (btn, what) => {
    const node = what === 'all' ? card.querySelector('.cred-rows') : value(what);
    getSelection().selectAllChildren(node);
    flash(btn, 'Выделено, скопируйте вручную');
  };

  card.addEventListener('click', (e) => {
    const btn = e.target.closest('.copy');
    if (!btn) return;
    const what = btn.dataset.copy;
    const payload = what === 'all'
      ? 'Вход: ' + text('url') + '\nЛогин: ' + text('login') + '\nПароль: ' + text('password')
      : text(what);
    if (!navigator.clipboard || !navigator.clipboard.writeText) {
      select(btn, what);
      return;
    }
    navigator.clipboard.writeText(payload).then(() => flash(btn, 'Скопировано', 'done'), () => select(btn, what));
  });
})();
