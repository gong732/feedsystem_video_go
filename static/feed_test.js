const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const source = fs.readFileSync(__dirname + '/app.js', 'utf8');
const refreshSource = source.slice(source.indexOf('async function refreshFeed()'), source.indexOf('// 翻旧：'));

function makeContext(api) {
  const list = { dataset: {}, insertAdjacentHTML() {} };
  const hint = { textContent: '' };
  const context = {
    feedCache: { items: [{ id: 1, created_ts: 1000 }], topCursor: '1000:1', cursor: '', ended: false },
    api, URLSearchParams, Set,
    $: id => id === 'feed-list' ? list : hint,
    cardHTML: () => '', initFollowStates() {}, loadFeed() {},
  };
  vm.runInNewContext(refreshSource, context);
  return context;
}

test('refresh consumes multiple pages, including same-millisecond videos', async () => {
  const requests = [];
  const context = makeContext(async path => {
    const q = new URLSearchParams(path.split('?')[1]);
    requests.push(q.toString());
    if (!q.has('cursor')) {
      return { list: [{ id: 3, created_ts: 1000 }, { id: 2, created_ts: 1000 }], next_cursor: '1000:3' };
    }
    return { list: [{ id: 4, created_ts: 1001 }], next_cursor: '' };
  });
  await context.refreshFeed();
  assert.deepEqual(Array.from(context.feedCache.items, v => v.id), [4, 3, 2, 1]);
  assert.equal(context.feedCache.topCursor, '1001:4');
  assert.equal(new URLSearchParams(requests[1]).get('since'), '1000:1');
  assert.equal(new URLSearchParams(requests[1]).get('cursor'), '1000:3');
});

test('refresh retries from the last successfully processed batch', async () => {
  let calls = 0;
  const context = makeContext(async path => {
    calls++;
    if (calls === 1) return { list: [{ id: 2, created_ts: 1000 }], next_cursor: '1000:2' };
    if (calls === 2) throw new Error('network');
    assert.equal(new URLSearchParams(path.split('?')[1]).get('since'), '1000:2');
    return { list: [{ id: 3, created_ts: 1000 }], next_cursor: '' };
  });
  await context.refreshFeed();
  assert.equal(context.feedCache.topCursor, '1000:2');
  await context.refreshFeed();
  assert.deepEqual(Array.from(context.feedCache.items, v => v.id), [3, 2, 1]);
});
