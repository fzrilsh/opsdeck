import type { ReactNode } from 'react';

interface ChatMarkdownProps {
  content: string;
}

function renderInline(text: string, keyPrefix: string): ReactNode[] {
  const nodes: ReactNode[] = [];
  const tokenRe =
    /(`[^`\n]+`|\*\*[^*\n]+?\*\*|__[^_\n]+?__|\*[^*\n]+?\*|\[[^\]]+\]\(https?:\/\/[^\s)]+\)|https?:\/\/[^\s<)]+)/g;

  let lastIdx = 0;
  let match: RegExpExecArray | null;
  let partIdx = 0;

  while ((match = tokenRe.exec(text)) !== null) {
    if (match.index > lastIdx) {
      nodes.push(text.slice(lastIdx, match.index));
    }
    const token = match[0];
    const k = `${keyPrefix}-${partIdx++}`;

    if (token.startsWith('`') && token.endsWith('`') && token.length >= 2) {
      nodes.push(
        <code
          key={k}
          className="rounded border border-[#23252a] bg-[#08090a] px-1 py-0.5 font-mono text-[12px] text-[#f7f8f8] break-all"
        >
          {token.slice(1, -1)}
        </code>,
      );
    } else if (
      (token.startsWith('**') && token.endsWith('**') && token.length >= 4) ||
      (token.startsWith('__') && token.endsWith('__') && token.length >= 4)
    ) {
      nodes.push(
        <strong key={k} className="font-semibold text-[#f7f8f8]">
          {renderInline(token.slice(2, -2), k)}
        </strong>,
      );
    } else if (token.startsWith('*') && token.endsWith('*') && token.length >= 3) {
      nodes.push(
        <em key={k} className="italic text-[#e5e5e6]">
          {token.slice(1, -1)}
        </em>,
      );
    } else if (token.startsWith('[') && token.includes('](') && token.endsWith(')')) {
      const splitIdx = token.indexOf('](');
      const label = token.slice(1, splitIdx);
      const href = token.slice(splitIdx + 2, -1);
      nodes.push(
        <a
          key={k}
          href={href}
          target="_blank"
          rel="noreferrer"
          className="text-[#4ea7fc] underline decoration-[#4ea7fc]/40 underline-offset-2 hover:decoration-[#4ea7fc] break-all"
        >
          {label}
        </a>,
      );
    } else if (token.startsWith('http://') || token.startsWith('https://')) {
      const trimmed = token.replace(/[.,;:!?)]+$/, '');
      const trailing = token.slice(trimmed.length);
      nodes.push(
        <a
          key={k}
          href={trimmed}
          target="_blank"
          rel="noreferrer"
          className="text-[#4ea7fc] underline decoration-[#4ea7fc]/40 underline-offset-2 hover:decoration-[#4ea7fc] break-all"
        >
          {trimmed}
        </a>,
      );
      if (trailing) nodes.push(trailing);
    } else {
      nodes.push(token);
    }

    lastIdx = match.index + token.length;
  }

  if (lastIdx < text.length) {
    nodes.push(text.slice(lastIdx));
  }
  return nodes;
}

function renderTextBlocks(chunk: string, baseKey: string): ReactNode[] {
  const lines = chunk.replace(/\r\n/g, '\n').split('\n');
  const blocks: ReactNode[] = [];
  let i = 0;
  let blockIdx = 0;

  while (i < lines.length) {
    const line = lines[i];
    const trimmed = line.trim();

    if (!trimmed) {
      i++;
      continue;
    }

    const headingMatch = /^(#{1,3})\s+(.+)$/.exec(trimmed);
    if (headingMatch) {
      const level = headingMatch[1].length;
      const cls =
        level === 1
          ? 'text-[15px] font-semibold text-[#f7f8f8]'
          : level === 2
            ? 'text-[14px] font-semibold text-[#f7f8f8]'
            : 'text-[13px] font-semibold text-[#f7f8f8]';
      blocks.push(
        <div key={`${baseKey}-h-${blockIdx++}`} className={cls}>
          {renderInline(headingMatch[2], `${baseKey}-h-${blockIdx}`)}
        </div>,
      );
      i++;
      continue;
    }

    if (/^[-*]\s+/.test(trimmed)) {
      const items: string[] = [];
      while (i < lines.length && /^[-*]\s+/.test(lines[i].trim())) {
        items.push(lines[i].trim().replace(/^[-*]\s+/, ''));
        i++;
      }
      const listKey = `${baseKey}-ul-${blockIdx++}`;
      blocks.push(
        <ul key={listKey} className="list-disc pl-5 space-y-1">
          {items.map((item, idx) => (
            <li key={`${listKey}-${idx}`}>{renderInline(item, `${listKey}-${idx}`)}</li>
          ))}
        </ul>,
      );
      continue;
    }

    if (/^\d+\.\s+/.test(trimmed)) {
      const items: string[] = [];
      while (i < lines.length && /^\d+\.\s+/.test(lines[i].trim())) {
        items.push(lines[i].trim().replace(/^\d+\.\s+/, ''));
        i++;
      }
      const listKey = `${baseKey}-ol-${blockIdx++}`;
      blocks.push(
        <ol key={listKey} className="list-decimal pl-5 space-y-1">
          {items.map((item, idx) => (
            <li key={`${listKey}-${idx}`}>{renderInline(item, `${listKey}-${idx}`)}</li>
          ))}
        </ol>,
      );
      continue;
    }

    const paraLines: string[] = [];
    while (
      i < lines.length &&
      lines[i].trim() !== '' &&
      !/^(#{1,3})\s+/.test(lines[i].trim()) &&
      !/^[-*]\s+/.test(lines[i].trim()) &&
      !/^\d+\.\s+/.test(lines[i].trim())
    ) {
      paraLines.push(lines[i]);
      i++;
    }
    const pKey = `${baseKey}-p-${blockIdx++}`;
    blocks.push(
      <p key={pKey} className="whitespace-pre-wrap break-words leading-relaxed">
        {paraLines.map((pl, idx) => (
          <span key={`${pKey}-${idx}`}>
            {idx > 0 && '\n'}
            {renderInline(pl, `${pKey}-${idx}`)}
          </span>
        ))}
      </p>,
    );
  }

  return blocks;
}

export function ChatMarkdown({ content }: ChatMarkdownProps) {
  const normalized = content.replace(/\r\n/g, '\n');
  const fenceSplit = normalized.split('```');
  const parts: ReactNode[] = [];

  for (let i = 0; i < fenceSplit.length; i++) {
    const segment = fenceSplit[i];
    if (i % 2 === 1) {
      const firstNewline = segment.indexOf('\n');
      const lang = firstNewline === -1 ? '' : segment.slice(0, firstNewline).trim();
      const code = firstNewline === -1 ? segment : segment.slice(firstNewline + 1);
      parts.push(
        <div
          key={`code-${i}`}
          className="rounded-lg border border-[#23252a] bg-[#08090a] overflow-hidden"
        >
          {lang && (
            <div className="border-b border-[#23252a] px-2.5 py-1 font-mono text-[10px] uppercase text-[#8a8f98]">
              {lang}
            </div>
          )}
          <pre className="overflow-x-auto p-2.5 font-mono text-[12px] text-[#f7f8f8] leading-relaxed">
            <code>{code.replace(/\n$/, '')}</code>
          </pre>
        </div>,
      );
    } else if (segment.trim()) {
      parts.push(...renderTextBlocks(segment, `seg-${i}`));
    }
  }

  if (parts.length === 0) {
    return <span className="whitespace-pre-wrap break-words">{content}</span>;
  }
  return <div className="space-y-2 break-words">{parts}</div>;
}
