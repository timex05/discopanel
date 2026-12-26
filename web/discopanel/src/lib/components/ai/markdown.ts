function escapeHtml(raw: string): string {
	return raw
		.replace(/&/g, '&amp;')
		.replace(/</g, '&lt;')
		.replace(/>/g, '&gt;')
		.replace(/"/g, '&quot;')
		.replace(/'/g, '&#39;');
}

function renderInline(escaped: string): string {
	const codeSpans: string[] = [];
	let out = escaped.replace(/`([^`]+)`/g, (_, code: string) => {
		const idx = codeSpans.length;
		codeSpans.push(
			`<code class="rounded bg-muted px-1 py-0.5 font-mono text-[0.82em] text-foreground">${code}</code>`
		);
		return `@@CODE${idx}@@`;
	});

	// Safe http/https links only
	out = out.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, (_, label: string, href: string) => {
		return `<a href="${href}" target="_blank" rel="noopener noreferrer" class="underline decoration-primary/50 underline-offset-2 hover:text-primary">${label}</a>`;
	});

	// Bold & italic
	out = out.replace(
		/\*\*([^*]+)\*\*/g,
		'<strong class="font-semibold text-foreground">$1</strong>'
	);
	out = out.replace(/(^|[^*])\*([^*]+)\*(?!\*)/g, '$1<em>$2</em>');

	// Restore inline code spans
	out = out.replace(/@@CODE(\d+)@@/g, (_, idx: string) => codeSpans[Number(idx)] ?? '');
	return out;
}

function renderTable(lines: string[]): string {
	const parseRow = (line: string) =>
		line
			.trim()
			.replace(/^\|/, '')
			.replace(/\|$/, '')
			.split('|')
			.map((c) => renderInline(c.trim()));

	const header = parseRow(lines[0]);
	const rows = lines.slice(2).map(parseRow);
	const ths = header
		.map((cell) => `<th class="border-b px-2.5 py-1.5 text-left font-medium">${cell}</th>`)
		.join('');
	const trs = rows
		.map(
			(row) =>
				`<tr class="border-b last:border-b-0">${row.map((cell) => `<td class="px-2.5 py-1.5 align-top">${cell}</td>`).join('')}</tr>`
		)
		.join('');
	return `<div class="my-2 overflow-x-auto rounded-md border"><table class="w-full border-collapse text-xs"><thead class="bg-muted/50"><tr>${ths}</tr></thead><tbody>${trs}</tbody></table></div>`;
}

/**
 * Renders assistant Markdown safely into HTML (strictly escapes all raw HTML first).
 */
export function renderMarkdown(markdown: string): string {
	if (!markdown) return '';
	const normalized = markdown.replace(/\r\n/g, '\n');

	// Split out fenced code blocks before escaping regular prose
	const blocks: { type: 'code' | 'text'; content: string; lang?: string }[] = [];
	const fenceRe = /```([a-zA-Z0-9_-]*)\n([\s\S]*?)```/g;
	let lastIndex = 0;
	let match: RegExpExecArray | null;
	while ((match = fenceRe.exec(normalized)) !== null) {
		if (match.index > lastIndex) {
			blocks.push({ type: 'text', content: normalized.slice(lastIndex, match.index) });
		}
		blocks.push({ type: 'code', lang: match[1] || '', content: match[2] });
		lastIndex = fenceRe.lastIndex;
	}
	if (lastIndex < normalized.length) {
		blocks.push({ type: 'text', content: normalized.slice(lastIndex) });
	}

	const htmlParts: string[] = [];

	for (const block of blocks) {
		if (block.type === 'code') {
			const langBadge = block.lang
				? `<div class="border-b bg-muted/60 px-2.5 py-1 font-mono text-[10px] text-muted-foreground">${escapeHtml(block.lang)}</div>`
				: '';
			htmlParts.push(
				`<div class="my-2 overflow-hidden rounded-md border bg-muted/40">${langBadge}<pre class="overflow-x-auto p-2.5 font-mono text-xs leading-relaxed"><code>${escapeHtml(block.content.replace(/\n$/, ''))}</code></pre></div>`
			);
			continue;
		}

		const escaped = escapeHtml(block.content);
		const lines = escaped.split('\n');
		let i = 0;
		while (i < lines.length) {
			const line = lines[i];
			const trimmed = line.trim();

			if (!trimmed) {
				i++;
				continue;
			}

			// Headings
			const headingMatch = trimmed.match(/^(#{1,4})\s+(.+)$/);
			if (headingMatch) {
				const level = headingMatch[1].length;
				const cls =
					level === 1
						? 'mt-3 mb-1.5 text-sm font-semibold text-foreground'
						: level === 2
							? 'mt-2.5 mb-1 text-sm font-semibold text-foreground'
							: 'mt-2 mb-1 text-xs font-semibold uppercase tracking-wide text-muted-foreground';
				htmlParts.push(`<div class="${cls}">${renderInline(headingMatch[2])}</div>`);
				i++;
				continue;
			}

			// Horizontal rule
			if (/^([-*_])\1{2,}$/.test(trimmed)) {
				htmlParts.push('<hr class="my-2 border-border" />');
				i++;
				continue;
			}

			// Pipe table
			if (
				trimmed.includes('|') &&
				i + 1 < lines.length &&
				/^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1])
			) {
				const tableLines: string[] = [lines[i], lines[i + 1]];
				i += 2;
				while (i < lines.length && lines[i].trim().includes('|')) {
					tableLines.push(lines[i]);
					i++;
				}
				htmlParts.push(renderTable(tableLines));
				continue;
			}

			// Blockquote
			if (trimmed.startsWith('&gt;')) {
				const quoteLines: string[] = [];
				while (i < lines.length && lines[i].trim().startsWith('&gt;')) {
					quoteLines.push(lines[i].trim().replace(/^&gt;\s?/, ''));
					i++;
				}
				htmlParts.push(
					`<blockquote class="my-2 border-l-2 border-primary/40 pl-3 text-xs text-muted-foreground">${renderInline(quoteLines.join('<br />'))}</blockquote>`
				);
				continue;
			}

			// Unordered list
			if (/^[-*+]\s+/.test(trimmed)) {
				const items: string[] = [];
				while (i < lines.length && /^[-*+]\s+/.test(lines[i].trim())) {
					items.push(`<li>${renderInline(lines[i].trim().replace(/^[-*+]\s+/, ''))}</li>`);
					i++;
				}
				htmlParts.push(`<ul class="my-1.5 list-disc space-y-1 pl-4">${items.join('')}</ul>`);
				continue;
			}

			// Ordered list
			if (/^\d+\.\s+/.test(trimmed)) {
				const items: string[] = [];
				while (i < lines.length && /^\d+\.\s+/.test(lines[i].trim())) {
					items.push(`<li>${renderInline(lines[i].trim().replace(/^\d+\.\s+/, ''))}</li>`);
					i++;
				}
				htmlParts.push(`<ol class="my-1.5 list-decimal space-y-1 pl-4">${items.join('')}</ol>`);
				continue;
			}

			// Paragraph
			const paraLines: string[] = [];
			while (
				i < lines.length &&
				lines[i].trim() !== '' &&
				!/^(#{1,4})\s+/.test(lines[i].trim()) &&
				!/^[-*+]\s+/.test(lines[i].trim()) &&
				!/^\d+\.\s+/.test(lines[i].trim()) &&
				!lines[i].trim().startsWith('&gt;')
			) {
				paraLines.push(lines[i]);
				i++;
			}
			htmlParts.push(
				`<p class="my-1.5 leading-relaxed first:mt-0 last:mb-0">${renderInline(paraLines.join('<br />'))}</p>`
			);
		}
	}

	return htmlParts.join('');
}
