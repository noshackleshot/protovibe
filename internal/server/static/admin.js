(() => {
  const nav = document.querySelector('.filters');
  if (!nav) return;
  const onlyOpen = nav.querySelector('#only-open');
  const rows = [...document.querySelectorAll('.row')];
  const archive = document.querySelector('.archive');
  const noMatch = document.querySelector('.no-match');
  let project = '';

  const apply = () => {
    let visible = 0;
    for (const row of rows) {
      row.hidden = !((!project || row.dataset.project === project) &&
        (!onlyOpen.checked || Number(row.dataset.open) > 0));
      if (!row.hidden) visible++;
    }
    if (archive) archive.hidden = !archive.querySelector('.row:not([hidden])');
    if (noMatch) noMatch.hidden = visible > 0;
  };

  nav.addEventListener('click', (e) => {
    const chip = e.target.closest('.chip');
    if (!chip) return;
    project = chip.dataset.project;
    for (const c of nav.querySelectorAll('.chip')) {
      c.setAttribute('aria-pressed', String(c === chip));
    }
    apply();
  });
  onlyOpen.addEventListener('change', apply);
  apply();
  nav.hidden = false;
})();
