import assert from 'node:assert/strict';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { runnerImport } from 'vite';

const lib = fileURLToPath(new URL('../src/lib', import.meta.url));
const config = { configFile: false, resolve: { alias: { $lib: lib } } };
const { module: i18n } = await runnerImport(lib + '/i18n/index.ts', config);
const { module: time } = await runnerImport(lib + '/utils/time.ts', config);
const { messages } = i18n;

test('English is the default and fallback for unsupported languages', () => {
	for (const tag of ['en', ' EN-us ', 'de-DE', '', 'constructor', '__proto__']) {
		assert.equal(i18n.resolveLocale(tag), 'en');
	}
	assert.equal(messages.save, 'Save');
});

test('counts and agreement stay inside the catalog', () => {
	assert.equal(messages.unsavedCount(0), '0 unsaved changes');
	assert.equal(messages.unsavedCount(1), '1 unsaved change');
	assert.equal(messages.unsavedCount(9), '9 unsaved changes');
	assert.equal(
		messages.serverSummary(1, 1, messages.playerCountLabel(1)),
		'1 of 1 server running · 1 player online'
	);
	assert.equal(
		messages.serverSummary(1, 3, messages.playerCountLabel(2)),
		'1 of 3 servers running · 2 players online'
	);
});

test('dynamic names remain plain text', () => {
	assert.equal(messages.greeting(5, '<admin>'), 'Good morning, <admin>');
	assert.equal(messages.greeting(12), 'Good afternoon');
	assert.equal(messages.greeting(18), 'Good evening');
	assert.equal(messages.deleteNamed('a$&{b}'), 'Delete "a$&{b}"?');
});

test('time helpers use the panel language and preserve relative time boundaries', () => {
	const now = new Date(2026, 11, 26, 12);
	assert.equal(time.formatDate(now), 'Dec 26, 2026');
	assert.equal(time.formatRelative(undefined, now), 'never');
	assert.equal(time.formatRelative(new Date(+now - 59999), now), 'just now');
	assert.equal(time.formatRelative(new Date(+now - 60000), now), '1m ago');
	assert.equal(time.formatRelative(new Date(+now - 86400000), now), 'yesterday');
	assert.equal(time.formatUptime(new Date(+now - 90000000), now), '1d 1h');
});

test('enum display text defaults to the protocol metadata and leaves machine names intact', async () => {
	const { module: meta } = await runnerImport(lib + '/proto-meta.ts', config);
	const { module: proto } = await runnerImport(lib + '/proto/discopanel/v1/storage_pb.ts', config);
	const schema = proto.ServerStatusSchema;
	const running = proto.ServerStatus.RUNNING;
	assert.equal(meta.enumName(schema, running), 'running');
	assert.equal(meta.enumLabel(schema, running), 'Running');
	assert.equal(meta.enumDesc(schema, running), 'Online and accepting players');
	assert.equal(meta.enumLabelOr(schema, -1), meta.enumLabel(schema, 0));
});
