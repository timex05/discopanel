import assert from 'node:assert/strict';
import test from 'node:test';

const { renderMarkdown } = (await import(
	new URL('./markdown.ts', import.meta.url).href
)) as typeof import('./markdown');

test('keeps ordered list numbering continuous across nested bullet items', () => {
	const md = [
		'You can connect to your **Test-Server** using Minecraft via two main ways:',
		'',
		'1. **Direct Port Connection:**',
		'   - Address: `localhost:25566` or `31.214.141.64:25566`.',
		'',
		'2. **Via DiscoPanel Proxy (if configured with hostnames):**',
		'   - DiscoPanel runs a built-in proxy on port `25565`.'
	].join('\n');

	const html = renderMarkdown(md);
	const olMatches = html.match(/<ol\b/g) ?? [];
	assert.equal(olMatches.length, 1, `expected a single <ol>, got HTML:\n${html}`);
	assert.match(
		html,
		/<ol[^>]*>[\s\S]*Direct Port Connection:[\s\S]*<ul[^>]*>[\s\S]*localhost:25566[\s\S]*<\/ul>[\s\S]*<\/li>[\s\S]*<li[^>]*>[\s\S]*Via DiscoPanel Proxy[\s\S]*<ul[^>]*>[\s\S]*25565[\s\S]*<\/ul>[\s\S]*<\/li>[\s\S]*<\/ol>/
	);
});

test('preserves start attribute when an ordered list is split by unindented content', () => {
	const md = ['1. **First:**', '- Detail A', '', '2. **Second:**', '- Detail B'].join('\n');

	const html = renderMarkdown(md);
	assert.match(html, /<ol[^>]*\sstart="2"[^>]*>/, `expected start="2" on second <ol>:\n${html}`);
});

test('escapes raw HTML and blocks javascript: links', () => {
	const md = [
		'<script>alert(1)</script>',
		'<img src=x onerror=alert(1)>',
		'[click](javascript:alert(1))',
		'[docs](https://discopanel.app/docs)'
	].join('\n\n');

	const html = renderMarkdown(md);
	assert.doesNotMatch(html, /<script/i);
	assert.doesNotMatch(html, /<img/i);
	assert.doesNotMatch(html, /href="javascript:/i);
	assert.match(html, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/);
	assert.match(
		html,
		/<a href="https:\/\/discopanel\.app\/docs" target="_blank" rel="noopener noreferrer"/
	);
});

test('renders GFM tables, fenced code blocks, and inline code safely', () => {
	const md = [
		'| Name | Value |',
		'| --- | --- |',
		'| `port` | `25565` |',
		'',
		'```yaml',
		'port: <25565>',
		'```'
	].join('\n');

	const html = renderMarkdown(md);
	assert.match(html, /<table\b/);
	assert.match(html, /<code[^>]*>port<\/code>/);
	assert.match(html, /yaml/);
	assert.match(html, /port: &lt;25565&gt;/);
});
