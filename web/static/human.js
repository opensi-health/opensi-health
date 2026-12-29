// Keep searches in the browser. Links and alert forms also work without JS.
(() => {
  const filters = document.getElementById('find-doctor');
  if (!filters) return;
  const search = document.getElementById('find-name');
  const specialty = document.getElementById('find-specialty');
  const when = document.getElementById('find-when');
  const doctors = document.querySelectorAll('[data-doctor]');

  function update() {
    const term = search.value.trim().toLowerCase();
    let visible = 0;
    for (const doctor of doctors) {
      const field = doctor.dataset.specialty;
      const title = doctor.querySelector('h2').textContent;
      const matches = (!specialty.value || specialty.value === field) &&
        (title + ' ' + field).toLowerCase().includes(term);
      let first = true;
      for (const day of doctor.querySelectorAll('[data-day]')) {
        let count = 0;
        for (const time of day.querySelectorAll('[data-at]')) {
          time.hidden = !time.dataset.at.includes(when.value);
          if (!time.hidden) count++;
        }
        day.hidden = count === 0;
        day.open = count > 0 && first;
        if (count) first = false;
        day.querySelector('[data-count]').textContent = count + ' open';
      }
      doctor.hidden = !matches || (when.value !== '' && first);
      if (!doctor.hidden) visible++;
    }
    document.getElementById('find-count').textContent = visible ?
      visible + (visible === 1 ? ' doctor' : ' doctors') + ' · Earliest openings first' :
      'No matches. Try a different time or set an email alert.';
  }

  for (const link of document.querySelectorAll('[data-follow]')) {
    link.addEventListener('click', () => {
      document.getElementById('watch-doctor').value = link.dataset.follow;
      document.getElementById('watch-when').value = when.value || 'any';
    });
  }
  filters.hidden = false;
  filters.addEventListener('input', update);
  update();
})();
