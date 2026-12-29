import DOMPurify from 'dompurify';
import { Marked, type RendererObject, type Tokens } from 'marked';

function escapeHtml(raw: string): string {
	return raw
		.replace(/&/g, '&amp;')
		.replace(/</g, '&lt;')
		.replace(/>/g, '&gt;')
		.replace(/"/g, '&quot;')
		.replace(/'/g, '&#39;');
}

function isSafeHref(href: string | null | undefined): href is string {
	if (!href) return false;
	const trimmed = href.trim();
	return /^https?:\/\//i.test(trimmed) || /^mailto:/i.test(trimmed);
}

const safeRenderer: RendererObject = {
	html({ text }: Tokens.HTML | Tokens.Tag): string {
		return escapeHtml(text);
	},

	code({ text, lang, escaped }: Tokens.Code): string {
		const language = (lang ?? '').trim().split(/\s+/)[0] ?? '';
		const langBadge = language
			? `<div class="border-b bg-muted/60 px-2.5 py-1 font-mono text-[10px] text-muted-foreground">${escapeHtml(language)}</div>`
			: '';
		const body = escaped ? text : escapeHtml(text);
		return `<div class="my-2 overflow-hidden rounded-md border bg-muted/40">${langBadge}<pre class="overflow-x-auto p-2.5 font-mono text-xs leading-relaxed"><code>${body}</code></pre></div>`;
	},

	codespan({ text }: Tokens.Codespan): string {
		return `<code class="rounded bg-muted px-1 py-0.5 font-mono text-[0.82em] text-foreground">${escapeHtml(text)}</code>`;
	},

	heading({ tokens, depth }: Tokens.Heading): string {
		const cls =
			depth === 1
				? 'mt-3 mb-1.5 text-sm font-semibold text-foreground first:mt-0'
				: depth === 2
					? 'mt-2.5 mb-1 text-sm font-semibold text-foreground first:mt-0'
					: 'mt-2 mb-1 text-xs font-semibold uppercase tracking-wide text-muted-foreground first:mt-0';
		return `<div class="${cls}">${this.parser.parseInline(tokens)}</div>`;
	},

	hr(): string {
		return '<hr class="my-2 border-border" />';
	},

	paragraph({ tokens }: Tokens.Paragraph): string {
		return `<p class="my-1.5 leading-relaxed first:mt-0 last:mb-0">${this.parser.parseInline(tokens)}</p>`;
	},

	blockquote({ tokens }: Tokens.Blockquote): string {
		return `<blockquote class="my-2 border-l-2 border-primary/40 pl-3 text-xs text-muted-foreground">${this.parser.parse(tokens)}</blockquote>`;
	},

	list(token: Tokens.List): string {
		const body = token.items.map((item) => this.listitem(item)).join('');
		const listClasses =
			'my-1.5 space-y-1 pl-5 [&_li]:leading-relaxed [&_li>p]:my-0.5 [&_li>p:first-child]:mt-0 [&_li>p:last-child]:mb-0 [&_ol]:my-1 [&_ul]:my-1';
		if (token.ordered) {
			const start =
				typeof token.start === 'number' && token.start !== 1 ? ` start="${token.start}"` : '';
			return `<ol${start} class="list-decimal ${listClasses}">${body}</ol>`;
		}
		return `<ul class="list-disc ${listClasses}">${body}</ul>`;
	},

	checkbox({ checked }: Tokens.Checkbox): string {
		return `<input type="checkbox" disabled${checked ? ' checked' : ''} class="mr-1.5 align-middle" />`;
	},

	table(token: Tokens.Table): string {
		const headerCells = token.header
			.map((cell) => {
				const align = cell.align ? ` style="text-align:${cell.align}"` : '';
				return `<th${align} class="border-b px-2.5 py-1.5 text-left font-medium">${this.parser.parseInline(cell.tokens)}</th>`;
			})
			.join('');
		const bodyRows = token.rows
			.map((row) => {
				const cells = row
					.map((cell) => {
						const align = cell.align ? ` style="text-align:${cell.align}"` : '';
						return `<td${align} class="px-2.5 py-1.5 align-top">${this.parser.parseInline(cell.tokens)}</td>`;
					})
					.join('');
				return `<tr class="border-b last:border-b-0">${cells}</tr>`;
			})
			.join('');
		return `<div class="my-2 overflow-x-auto rounded-md border"><table class="w-full border-collapse text-xs"><thead class="bg-muted/50"><tr>${headerCells}</tr></thead><tbody>${bodyRows}</tbody></table></div>`;
	},

	strong({ tokens }: Tokens.Strong): string {
		return `<strong class="font-semibold text-foreground">${this.parser.parseInline(tokens)}</strong>`;
	},

	del({ tokens }: Tokens.Del): string {
		return `<del class="text-muted-foreground line-through">${this.parser.parseInline(tokens)}</del>`;
	},

	link({ href, title, tokens }: Tokens.Link): string {
		const label = this.parser.parseInline(tokens);
		if (!isSafeHref(href)) {
			return label;
		}
		const titleAttr = title ? ` title="${escapeHtml(title)}"` : '';
		return `<a href="${escapeHtml(href.trim())}"${titleAttr} target="_blank" rel="noopener noreferrer" class="underline decoration-primary/50 underline-offset-2 hover:text-primary">${label}</a>`;
	},

	image({ href, text }: Tokens.Image): string {
		const alt = text || href || '';
		return escapeHtml(alt);
	}
};

const markdownParser = new Marked({
	async: false,
	gfm: true,
	breaks: true
});
markdownParser.use({ renderer: safeRenderer });

const PURIFY_CONFIG = {
	ALLOWED_TAGS: [
		'a',
		'blockquote',
		'br',
		'code',
		'del',
		'div',
		'em',
		'hr',
		'input',
		'li',
		'ol',
		'p',
		'pre',
		'strong',
		'table',
		'tbody',
		'td',
		'th',
		'thead',
		'tr',
		'ul'
	],
	ALLOWED_ATTR: [
		'class',
		'href',
		'rel',
		'start',
		'style',
		'target',
		'title',
		'type',
		'disabled',
		'checked'
	],
	ALLOWED_URI_REGEXP: /^(?:https?:|mailto:)/i,
	ALLOW_DATA_ATTR: false
};

/**
 * Renders assistant Markdown safely into HTML using CommonMark/GFM parsing,
 * raw HTML escaping, URL scheme filtering, and DOMPurify allowlist sanitization.
 */
export function renderMarkdown(markdown: string): string {
	if (!markdown) return '';
	const rendered = markdownParser.parse(markdown.replace(/\r\n/g, '\n')) as string;
	if (typeof window !== 'undefined' && typeof DOMPurify?.sanitize === 'function') {
		return DOMPurify.sanitize(rendered, PURIFY_CONFIG);
	}
	return rendered;
}
