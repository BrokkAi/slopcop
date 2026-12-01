// An HTML comment in a page's source is a note for the page's editors. Markdown would carry it into the
// page's HTML, where anyone who views the source reads it, so it is taken out of the tree. src/llms.ts
// does the same for the Markdown versions.

// Raw HTML that is nothing but comments. Raw HTML that holds anything else is left as it is.
const ONLY_COMMENTS = /^\s*(?:<!--[\s\S]*?-->\s*)+$/;

function isComment(node) {
  if (!node || typeof node !== 'object') return false;
  if (node.type === 'comment') return true;
  return node.type === 'raw' && typeof node.value === 'string' && ONLY_COMMENTS.test(node.value);
}

export default function rehypeStripComments() {
  return (tree) => {
    const stack = [tree];
    while (stack.length > 0) {
      const node = stack.pop();
      if (!node || !Array.isArray(node.children)) continue;
      node.children = node.children.filter((child) => !isComment(child));
      stack.push(...node.children);
    }
  };
}

export { isComment };
