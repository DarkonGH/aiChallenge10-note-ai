/**
 * Minimal server-sent events parser. Works both in browsers and in React
 * Native, where the caller feeds it decoded text chunks from either
 * `fetch` streams or XMLHttpRequest progress events.
 */
export interface RawEvent {
  event: string;
  data: string;
}

export class SseParser {
  private buffer = "";

  push(chunk: string): RawEvent[] {
    this.buffer += chunk.replace(/\r\n/g, "\n");
    const out: RawEvent[] = [];
    let index = this.buffer.indexOf("\n\n");
    while (index !== -1) {
      const raw = this.buffer.slice(0, index);
      this.buffer = this.buffer.slice(index + 2);
      const parsed = parseBlock(raw);
      if (parsed) out.push(parsed);
      index = this.buffer.indexOf("\n\n");
    }
    return out;
  }

  flush(): RawEvent[] {
    const rest = this.buffer.trim();
    this.buffer = "";
    const parsed = rest ? parseBlock(rest) : null;
    return parsed ? [parsed] : [];
  }
}

function parseBlock(raw: string): RawEvent | null {
  let event = "message";
  const data: string[] = [];
  for (const line of raw.split("\n")) {
    if (line.startsWith("event:")) event = line.slice(6).trim();
    else if (line.startsWith("data:")) data.push(line.slice(5).trimStart());
    // id:, retry: and comment lines are ignored by this API
  }
  if (data.length === 0) return null;
  return { event, data: data.join("\n") };
}
