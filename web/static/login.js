const form = document.getElementById('login');
const error = form.querySelector('.error');
form.addEventListener('submit', async (event) => {
  event.preventDefault();
  const button = form.querySelector('button');
  button.disabled = true;
  error.hidden = true;
  try {
    const res = await fetch('/api/login', {
      method: 'POST',
      headers: { 'X-EagleShare': '1', 'Content-Type': 'application/json' },
      body: JSON.stringify({ password: form.password.value }),
    });
    if (res.ok) {
      const check = await fetch('/api/state', { headers: { 'X-EagleShare': '1' } });
      if (check.ok) {
        location.reload();
        return;
      }
      // With an https BASE_URL the browser only keeps the login on https.
      error.textContent = 'Der Browser hat die Anmeldung nicht gespeichert. Öffne die Verwaltung über die https-Adresse.';
    } else {
      error.textContent = (await res.json()).error;
    }
  } catch {
    error.textContent = 'Der Server ist nicht erreichbar.';
  }
  error.hidden = false;
  button.disabled = false;
  form.password.select();
});
