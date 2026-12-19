// mock.js — mock Anthropic Messages API (SSE) to capture the SHAPE of a
// Claude Code session without calling any real model.
// Claude Code speaks the Anthropic API; this mock returns a valid stream
// (message_start / content_block_* / message_delta / message_stop) with usage.
// What Claude Code WRITES to ~/.claude/projects/*.jsonl is its own and real;
// only the model text is synthetic (irrelevant for schema verification).
'use strict';
const http = require('http');
const PORT = Number(process.env.MOCK_PORT || 8787);

function sse(res) {
  res.writeHead(200, {
    'Content-Type': 'text/event-stream; charset=utf-8',
    'Cache-Control': 'no-cache',
    Connection: 'keep-alive',
  });
}
function send(res, event, data) {
  res.write('event: ' + event + '\ndata: ' + JSON.stringify(data) + '\n\n');
}

const server = http.createServer((req, res) => {
  const url = (req.url || '').split('?')[0];

  // count_tokens (optional, some builds call it)
  if (req.method === 'POST' && url.endsWith('/count_tokens')) {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ input_tokens: 42 }));
    return;
  }

  if (req.method === 'POST' && url.endsWith('/messages')) {
    let body = '';
    req.on('data', (c) => (body += c));
    req.on('end', () => {
      let model = 'claude-sonnet-4-5';
      try {
        const j = JSON.parse(body);
        if (j && j.model) model = j.model;
      } catch (_) { /* ignore */ }

      const msgId = 'msg_mock_' + Date.now().toString(36);
      sse(res);
      send(res, 'message_start', {
        type: 'message_start',
        message: {
          id: msgId,
          type: 'message',
          role: 'assistant',
          model,
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: {
            input_tokens: 123,
            output_tokens: 1,
            cache_creation_input_tokens: 500,
            cache_read_input_tokens: 1500,
          },
        },
      });
      send(res, 'content_block_start', {
        type: 'content_block_start',
        index: 0,
        content_block: { type: 'text', text: '' },
      });
      send(res, 'content_block_delta', {
        type: 'content_block_delta',
        index: 0,
        delta: { type: 'text_delta', text: 'Hecho: ' },
      });
      send(res, 'content_block_delta', {
        type: 'content_block_delta',
        index: 0,
        delta: { type: 'text_delta', text: 'captura simulada, formato real de Claude Code.' },
      });
      send(res, 'content_block_stop', { type: 'content_block_stop', index: 0 });
      send(res, 'message_delta', {
        type: 'message_delta',
        delta: { stop_reason: 'end_turn', stop_sequence: null },
        usage: { output_tokens: 9 },
      });
      send(res, 'message_stop', { type: 'message_stop' });
      res.end();
    });
    return;
  }

  res.writeHead(404, { 'Content-Type': 'application/json' });
  res.end('{}');
});

server.listen(PORT, '0.0.0.0', () => {
  console.log('mock anthropic listening on ' + PORT);
});
