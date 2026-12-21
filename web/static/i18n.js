// English texts are the keys; the page brings the dictionary of its language.
const MESSAGES = JSON.parse(document.getElementById('messages').textContent);
const LANG = document.documentElement.lang;
// Within the language, dates follow the region set in the browser.
const LOCALE = navigator.language.startsWith(LANG) ? navigator.language : LANG;

function t(text, values = {}) {
  return (MESSAGES[text] || text).replace(/\{(\w+)\}/g, (match, name) => values[name] ?? match);
}
const count = (n, one, many) => t(n === 1 ? one : many, { n });
