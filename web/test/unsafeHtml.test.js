import test from 'node:test'
import assert from 'node:assert/strict'
import { hasEditorUnsafeHtml } from '../src/utils/unsafeHtml.js'

test('warns about embedded HTML the editor cannot keep', () => {
  for (const md of ['<details>', 'a <svg viewBox="0 0 1 1">', '\\\\<details>', 'a\n<iframe src="x">']) {
    assert.equal(hasEditorUnsafeHtml(md), true, md)
  }
})

test('does not warn about typed text stored escaped', () => {
  for (const md of ['\\<details>', 'the \\<form> field', '\\\\\\<details>', '<company>', '', undefined]) {
    assert.equal(hasEditorUnsafeHtml(md), false, md)
  }
})
