// Copy buttons, tabs and the search filter (templates, guides). Every page works without it.
(() => {
const d = document, all = (s, r = d) => [...r.querySelectorAll(s)], set = (e, a) => { for (const k in a) e.setAttribute(k, a[k]); return e; };
for (const b of all('[data-copy]')) {
b.hidden = false;
b.onclick = () => navigator.clipboard.writeText(d.getElementById(b.dataset.copy).textContent.trim()).then(() => { b.textContent = 'Copied'; setTimeout(() => (b.textContent = 'Copy'), 2000); });
}
for (const box of all('[data-tabs]')) {
const panels = all('[data-tab]', box), list = set(d.createElement('div'), { role: 'tablist', 'aria-label': box.dataset.tabs });
const pick = (i) => panels.forEach((p, j) => { p.hidden = i !== j; set(list.children[j], { 'aria-selected': i === j, tabindex: i === j ? 0 : -1 }); });
panels.forEach((p, i) => {
const t = set(d.createElement('button'), { type: 'button', role: 'tab', id: p.id + '-tab', 'aria-controls': p.id });
t.textContent = p.dataset.tab;
t.onclick = () => pick(i);
list.append(t);
set(p, { role: 'tabpanel', 'aria-labelledby': t.id });
});
list.onkeydown = (e) => {
const n = panels.length, i = [...list.children].indexOf(d.activeElement);
const to = { ArrowRight: (i + 1) % n, ArrowLeft: (i + n - 1) % n, Home: 0, End: n - 1 }[e.key];
if (to >= 0) { e.preventDefault(); pick(to); list.children[to].focus(); }
};
box.prepend(list);
pick(0);
}
const find = d.getElementById('find');
if (find) {
find.parentElement.hidden = false;
find.oninput = () => {
const q = find.value.trim().toLowerCase();
let n = 0;
for (const c of all('.cat')) {
let m = 0;
for (const a of all('li', c)) { a.hidden = !(a.textContent + (a.dataset.find || '')).toLowerCase().includes(q); if (!a.hidden) m++; }
c.hidden = !m;
n += m;
}
d.getElementById('found').textContent = q ? (n ? n + ' found' : 'No matches. Try another word.') : '';
d.querySelector('.chips').hidden = !!q;
};
}
})();
