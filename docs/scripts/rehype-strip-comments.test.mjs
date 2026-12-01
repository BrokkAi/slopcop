import assert from 'node:assert/strict';
import { test } from 'node:test';
import rehypeStripComments from '../rehype-strip-comments.mjs';

const text = (value) => ({ type: 'text', value });
const element = (tagName, children) => ({ type: 'element', tagName, properties: {}, children });

function strip(children) {
  const tree = { type: 'root', children };
  rehypeStripComments()(tree);
  return tree.children;
}

test('a comment node is taken out at any depth', () => {
  const out = strip([
    { type: 'comment', value: ' TODO: untested ' },
    element('p', [text('kept'), { type: 'comment', value: ' note ' }]),
  ]);
  assert.deepEqual(out, [element('p', [text('kept')])]);
});

test('raw HTML that is only comments is taken out', () => {
  const out = strip([
    { type: 'raw', value: '<!-- TODO: one\ntwo -->' },
    { type: 'raw', value: '  <!-- a --> <!-- b -->\n' },
    element('p', [text('kept')]),
  ]);
  assert.deepEqual(out, [element('p', [text('kept')])]);
});

test('raw HTML that holds more than a comment is left alone', () => {
  const raw = { type: 'raw', value: '<!-- note --><details>kept</details>' };
  assert.deepEqual(strip([raw]), [raw]);
});

test('text that looks like a comment is not one', () => {
  const code = element('code', [text('<!-- ... -->')]);
  assert.deepEqual(strip([code]), [code]);
});
