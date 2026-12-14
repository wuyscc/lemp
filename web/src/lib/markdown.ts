export type MarkdownInline =
	| { type: 'text'; value: string }
	| { type: 'code'; value: string }
	| { type: 'strong'; children: MarkdownInline[] }
	| { type: 'em'; children: MarkdownInline[] }
	| { type: 'link'; label: string; href: string };

export type MarkdownBlock =
	| { type: 'heading'; level: 1 | 2 | 3 | 4; inlines: MarkdownInline[] }
	| { type: 'list'; ordered: boolean; items: MarkdownInline[][] }
	| { type: 'code'; lang: string; text: string }
	| { type: 'quote'; inlines: MarkdownInline[] }
	| { type: 'hr' }
	| { type: 'paragraph'; inlines: MarkdownInline[] };

function isSafeURL(href: string): boolean {
	return /^https?:\/\/[^\s)]+$/i.test(href.trim());
}

function pushText(out: MarkdownInline[], value: string) {
	if (!value) return;
	const prev = out[out.length - 1];
	if (prev?.type === 'text') prev.value += value;
	else out.push({ type: 'text', value });
}

export function parseInline(text: string): MarkdownInline[] {
	const out: MarkdownInline[] = [];
	let i = 0;

	while (i < text.length) {
		if (text[i] === '`') {
			const end = text.indexOf('`', i + 1);
			if (end !== -1) {
				out.push({ type: 'code', value: text.slice(i + 1, end) });
				i = end + 1;
				continue;
			}
		}

		if (text.startsWith('**', i)) {
			const end = text.indexOf('**', i + 2);
			if (end > i + 2) {
				out.push({ type: 'strong', children: parseInline(text.slice(i + 2, end)) });
				i = end + 2;
				continue;
			}
		}

		if (text[i] === '*' && text[i + 1] !== '*') {
			const end = text.indexOf('*', i + 1);
			if (end > i + 1) {
				out.push({ type: 'em', children: parseInline(text.slice(i + 1, end)) });
				i = end + 1;
				continue;
			}
		}

		if (text[i] === '[') {
			const closeBracket = text.indexOf(']', i + 1);
			if (closeBracket !== -1 && text[closeBracket + 1] === '(') {
				const closeParen = text.indexOf(')', closeBracket + 2);
				if (closeParen !== -1) {
					const label = text.slice(i + 1, closeBracket);
					const href = text.slice(closeBracket + 2, closeParen).trim();
					if (label && isSafeURL(href)) {
						out.push({ type: 'link', label, href });
						i = closeParen + 1;
						continue;
					}
				}
			}
		}

		pushText(out, text[i]);
		i++;
	}

	return out;
}

const HEADING_RE = /^(#{1,4})\s+(.+?)\s*#*$/;
const UNORDERED_RE = /^\s*[-*+]\s+(.+)$/;
const ORDERED_RE = /^\s*\d+\.\s+(.+)$/;
const HR_RE = /^\s*(?:-{3,}|\*{3,}|_{3,})\s*$/;
const FENCE_RE = /^```(\S*)\s*$/;

function isBlockStart(line: string): boolean {
	return (
		HEADING_RE.test(line) ||
		UNORDERED_RE.test(line) ||
		ORDERED_RE.test(line) ||
		HR_RE.test(line) ||
		FENCE_RE.test(line) ||
		line.trimStart().startsWith('> ')
	);
}

export function parseMarkdown(source: string): MarkdownBlock[] {
	const lines = source.replace(/\r\n?/g, '\n').split('\n');
	const blocks: MarkdownBlock[] = [];
	let i = 0;

	while (i < lines.length) {
		const line = lines[i];
		if (!line.trim()) {
			i++;
			continue;
		}

		const fence = FENCE_RE.exec(line.trim());
		if (fence) {
			const lang = fence[1] ?? '';
			const body: string[] = [];
			i++;
			while (i < lines.length && !lines[i].trim().startsWith('```')) {
				body.push(lines[i]);
				i++;
			}
			if (i < lines.length) i++;
			blocks.push({ type: 'code', lang, text: body.join('\n') });
			continue;
		}

		if (HR_RE.test(line)) {
			blocks.push({ type: 'hr' });
			i++;
			continue;
		}

		const heading = HEADING_RE.exec(line);
		if (heading) {
			const level = heading[1].length as 1 | 2 | 3 | 4;
			blocks.push({ type: 'heading', level, inlines: parseInline(heading[2]) });
			i++;
			continue;
		}

		if (line.trimStart().startsWith('> ')) {
			const quoteLines: string[] = [];
			while (i < lines.length && lines[i].trimStart().startsWith('> ')) {
				quoteLines.push(lines[i].trimStart().slice(2));
				i++;
			}
			blocks.push({ type: 'quote', inlines: parseInline(quoteLines.join(' ')) });
			continue;
		}

		const unordered = UNORDERED_RE.exec(line);
		const ordered = !unordered ? ORDERED_RE.exec(line) : null;
		if (unordered || ordered) {
			const isOrdered = !!ordered;
			const itemRe = isOrdered ? ORDERED_RE : UNORDERED_RE;
			const items: MarkdownInline[][] = [];
			while (i < lines.length) {
				const match = itemRe.exec(lines[i]);
				if (!match) break;
				const parts = [match[1].trim()];
				i++;
				while (
					i < lines.length &&
					lines[i].trim() !== '' &&
					!isBlockStart(lines[i])
				) {
					parts.push(lines[i].trim());
					i++;
				}
				items.push(parseInline(parts.join(' ')));
			}
			blocks.push({ type: 'list', ordered: isOrdered, items });
			continue;
		}

		const paraLines: string[] = [];
		while (i < lines.length && lines[i].trim() !== '' && !isBlockStart(lines[i])) {
			paraLines.push(lines[i].trim());
			i++;
		}
		blocks.push({ type: 'paragraph', inlines: parseInline(paraLines.join(' ')) });
	}

	return blocks;
}
