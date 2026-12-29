// DOMPurify deletes a whole element whose markup and text both look like tags,
// and a comment beside text such as "<company name>" is enough. It deletes every
// comment anyway, so they are deleted before that check. The parse of the whole
// page decides what is a comment. Importing this registers the hook once for
// every DOMPurify.sanitize call.
import DOMPurify from 'dompurify'

const COMMENT_NODE = 8
// The prototype getter: a form field named "childNodes" would shadow the property.
const childNodes = globalThis.window && Object.getOwnPropertyDescriptor(window.Node.prototype, 'childNodes').get

export function removeCommentNodes(node) {
  for (const child of [...childNodes.call(node)]) {
    if (child.nodeType === COMMENT_NODE) child.remove()
  }
}

// Without a DOM, as in some tests, DOMPurify has no hooks and cannot sanitize.
DOMPurify.addHook?.('beforeSanitizeElements', removeCommentNodes)
