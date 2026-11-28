import { render } from 'pele';
import { defineMdastPlugin } from 'satteri';

// Astro calls the factory per document, keeping SVG accessibility IDs unique.
export function mermaid() {
  let diagram = 0;
  return defineMdastPlugin({
    name: 'mermaid-diagrams',
    code(node) {
      if (node.lang !== 'mermaid') return;
      const { svg } = render(node.value, {
        idPrefix: `diagram-${diagram++}`,
        fontSize: 16,
        maxWidth: 576,
        autoDirection: false,
        responsive: false,
      });
      return { raw: `<figure class="mermaid-diagram" tabindex="0">${svg}</figure>`, mdxExpressions: false };
    },
  });
}
