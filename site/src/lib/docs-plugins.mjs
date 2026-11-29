// Sätteri plugins for the published docs (plan 0014 sections 3.2 and 3.3).
//  - Wraps every <table> in a focusable, labelled scroll region (the "Scroll sideways" cue
//    is added to the rendered HTML by addScrollCue, because a plugin cannot both wrap a node
//    and insert a sibling before it). Markdown tables have no <caption>, so a visually hidden one is added from
//    the nearest heading, and the region is labelled by it (aria-labelledby).
export function docsHastPlugin() {
	let heading = '';
	let n = 0;
	return {
		name: 'docs-hast',
		element: {
			filter: ['h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'table'],
			visit(node, ctx) {
				if (node.tagName !== 'table') {
					heading = ctx.textContent(node).trim();
					return;
				}
				n++;
				const id = `doc-table-${n}`;
				const hasCaption = (node.children ?? []).some((c) => c.type === 'element' && c.tagName === 'caption');
				if (!hasCaption) {
					const label = heading ? `Table ${n}, under "${heading}"` : `Table ${n}`;
					ctx.prependChild(node, { type: 'element', tagName: 'caption', properties: { id, className: ['sr-only'] }, children: [{ type: 'text', value: label }] });
				}
				ctx.wrapNode(node, {
					type: 'element',
					tagName: 'div',
					properties: { className: ['table-region'], role: 'region', tabIndex: 0, 'aria-labelledby': id },
					children: [],
				});
			},
		},
	};
}

/**
 * An mdast plugin: replaces the disabled checkbox of a task-list item ("- [x] ...") with a text
 * mark, because an unlabelled form control is an accessibility error and the roadmap is mostly
 * task lists. The mark is a hidden word for assistive technology plus a CSS-drawn tick or circle.
 */
export function taskMarksPlugin() {
	return {
		name: 'task-marks',
		listItem(node, ctx) {
			if (typeof node.checked !== 'boolean') return;
			const done = node.checked;
			const first = node.children?.[0];
			ctx.setField(node, 'checked', undefined);
			const mark = `<span class="sr-only">${done ? 'Done: ' : 'Not done yet: '}</span><span class="task-mark ${done ? 'task-done' : 'task-open'}" aria-hidden="true"></span>`;
			if (first && first.type === 'paragraph') ctx.prependChild(first, { type: 'html', value: mark });
			else ctx.prependChild(node, { type: 'paragraph', children: [{ type: 'html', value: mark }] });
		},
	};
}
