const REFRESH_INTERVAL_MS = 1000;
const STATUS_BOUNDARIES = {
    SUCCESS: 300,
    REDIRECT: 400,
    CLIENT_ERROR: 500
};

let requestsData = [];
let selectedId = null;
// Full record of the selected request, fetched on its own because the polled
// list carries no headers or bodies. Kept after busy traffic pushes the
// request out of the history, so that its details stay open.
let selectedReq = null;
// The list entry selectedReq was fetched for; when it changes (a WebSocket's
// counters), the record is fetched again. Empty until a fetch succeeds.
let selectedSummary = '';
let paused = false;
// The app the tunnel forwards to, from /api/status; Copy as curl targets it.
let localURL = '';
// Requests the server had recorded when the list was last fetched; a paused
// dashboard compares it with the current total to count new ones.
let totalAtFetch = 0;
let lastRequestsPayload = '';
let lastDetailsPayload = '';
let lastMessagesPayload = '';

function getStatusClass(statusCode) {
    if (!statusCode) return 'status-pending';
    if (statusCode < STATUS_BOUNDARIES.SUCCESS) return 'status-2xx';
    if (statusCode < STATUS_BOUNDARIES.REDIRECT) return 'status-3xx';
    if (statusCode < STATUS_BOUNDARIES.CLIENT_ERROR) return 'status-4xx';
    return 'status-5xx';
}

// Escapes quotes too: the result is also placed inside attribute values, where
// textContent/innerHTML serialization would leave a `"` from a request URL intact.
function escapeHtml(text) {
    return String(text).replace(/[&<>"']/g, c => ({
        '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
    })[c]);
}

function formatHeaders(headers) {
    if (!headers || Object.keys(headers).length === 0) {
        return '<span class="no-content">No headers</span>';
    }
    return Object.entries(headers).map(([name, values]) =>
        '<div class="header-row">' +
        '<span class="header-name">' + escapeHtml(name) + ':</span>' +
        '<span class="header-value">' + escapeHtml(values.join(', ')) + '</span>' +
        '</div>'
    ).join('');
}

// Indents text if it is JSON, else returns it as is. Numbers keep their digits
// as sent: as JS numbers, IDs past 2^53 would be rounded and 1.0 become 1. A
// browser without JSON.rawJSON shows JSON holding numbers unindented.
function prettyJSON(text) {
    try {
        return JSON.stringify(JSON.parse(text, (key, value, context) =>
            typeof value === 'number' ? JSON.rawJSON(context.source) : value), null, 2);
    } catch {
        return text;
    }
}

// Control characters that text does not hold, but nearly any image, archive or
// compressed body does. Not a UTF-8 check: text may be in another charset, or
// cut in the middle of a character.
const BINARY = /[\x00-\x08\x0e-\x1a\x1c-\x1f]/;

// The value of a header, or '' if there is none.
function header(headers, name) {
    return ((headers || {})[name] || [''])[0];
}

// incomplete: the body's end was never read, so size is not its full size.
// encoding: the Content-Encoding body is still in, named if it is binary.
function formatBody(body, size, incomplete, encoding) {
    if (!body && !size && !incomplete) {
        return '<span class="no-content">No body</span>';
    }
    // atob gives one character per byte; the byte count is what size compares with.
    const raw = atob(body || '');
    if (BINARY.test(raw)) {
        return '<span class="no-content">Binary body' + (encoding ? ' (' + escapeHtml(encoding) + ')' : '') +
            ', ' + (incomplete ? 'over ' : '') + (size || raw.length).toLocaleString() + ' bytes</span>';
    }
    const decoded = decodeUTF8(raw);
    let html = escapeHtml(prettyJSON(decoded));
    if (size > raw.length || incomplete) {
        html += (html && '\n\n') + '<span class="no-content">Truncated: showing first ' +
            raw.length.toLocaleString() + (incomplete ? '' : ' of ' + size.toLocaleString()) + ' bytes</span>';
    }
    return html;
}

function formatBytes(n) {
    if (n < 1024) return n + ' B';
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
    return (n / (1024 * 1024)).toFixed(1) + ' MB';
}

function formatResponseBody(req) {
    if (!req.Done && !req.ResponseBody) return '<span class="no-content">Not finished yet</span>';
    if (!req.ResponseBodyDecoded) {
        return formatBody(req.ResponseBody, req.ResponseBodySize, false, header(req.ResponseHeaders, 'Content-Encoding'));
    }
    return formatBody(req.ResponseBody, 0, req.ResponseBodyCut) +
        '\n\n<span class="no-content">Decompressed from ' + req.ResponseBodySize.toLocaleString() +
        ' bytes of ' + escapeHtml(req.ResponseBodyDecoded) + '</span>';
}

function formatRequestBody(req) {
    if (!req.Done && !req.RequestBody) return '<span class="no-content">Shown once the request is finished</span>';
    return formatBody(req.RequestBody, req.RequestBodySize, req.RequestBodyIncomplete,
        header(req.RequestHeaders, 'Content-Encoding'));
}

// Duration arrives in nanoseconds, as Go encodes a time.Duration.
function formatDuration(ns) {
    const ms = ns / 1e6;
    if (ms < 1000) return Math.floor(ms) + ' ms';
    if (ms < 99950) return (ms / 1000).toFixed(1) + ' s';
    const s = Math.floor(ms / 1000), min = Math.floor(s / 60);
    return min < 60 ? min + ' min ' + s % 60 + ' s' : Math.floor(min / 60) + ' h ' + min % 60 + ' min';
}

// The total, which includes sending the body to the visitor, only when it says
// something: for a large download or an event stream.
function formatDurations(req) {
    const total = req.Total - req.Duration >= 1e9 ? ' / ' + formatDuration(req.Total) : '';
    return formatDuration(req.Duration) + total;
}

function decodeUTF8(binary) {
    return new TextDecoder().decode(Uint8Array.from(binary, c => c.charCodeAt(0)));
}

function formatRows(rows) {
    return rows.map(([name, value]) =>
        '<div class="header-row">' +
        '<span class="header-name">' + escapeHtml(name) + ':</span>' +
        '<span class="header-value">' + escapeHtml(value) + '</span>' +
        '</div>'
    ).join('');
}

function formatStream(req) {
    const stream = req.Stream;
    const opened = new Date(req.Timestamp);
    const rows = [['Opened', opened.toLocaleTimeString()], ['Handshake', formatDuration(req.Duration)]];
    if (stream.Open) {
        rows.push(['State', 'open']);
    } else {
        const seconds = (new Date(stream.ClosedAt) - opened) / 1000;
        rows.push(['State', 'closed after ' + seconds.toFixed(1) + ' s']);
    }
    rows.push(
        ['Sent to app', formatBytes(stream.BytesToApp)],
        ['Received from app', formatBytes(stream.BytesFromApp)],
        ['Messages', String(stream.Messages)]
    );
    return formatRows(rows);
}

function formatPayload(msg) {
    const raw = msg.Payload ? atob(msg.Payload) : '';
    let text;
    if (msg.Type === 'close') {
        if (raw.length < 2) return '';
        text = String((raw.charCodeAt(0) << 8) | raw.charCodeAt(1));
        if (raw.length > 2) text += ' ' + decodeUTF8(raw.slice(2));
    } else if (msg.Type === 'binary') {
        text = Array.from(raw, c => c.charCodeAt(0).toString(16).padStart(2, '0')).join(' ');
    } else {
        text = prettyJSON(decodeUTF8(raw));
    }
    if (!text) return '';
    let html = escapeHtml(text);
    if (msg.Size > raw.length) {
        html += '\n\n<span class="no-content">Truncated: showing first ' +
            raw.length.toLocaleString() + ' of ' + msg.Size.toLocaleString() + ' bytes</span>';
    }
    return html;
}

// Arrows follow the browser's point of view, as in its developer tools: up
// is sent to the app, down is received from it.
function renderMessage(msg) {
    const payload = formatPayload(msg);
    return '<li class="message ' + (msg.FromApp ? 'from-app' : 'to-app') + '">' +
        '<div class="message-meta">' +
        '<span class="message-dir" title="' + (msg.FromApp ? 'Received from app' : 'Sent to app') + '">' +
        (msg.FromApp ? '&darr;' : '&uarr;') + '</span>' +
        '<span class="message-type">' + escapeHtml(msg.Type) + '</span>' +
        '<span class="message-size">' + formatBytes(msg.Size) + '</span>' +
        '<span class="time">' + new Date(msg.Timestamp).toLocaleTimeString() + '</span>' +
        '</div>' +
        (payload ? '<pre class="message-payload">' + payload + '</pre>' : '') +
        '</li>';
}

async function refreshMessages() {
    const req = requestsData.find(r => r.UUID === selectedId);
    if (!req || !req.Stream) return;

    try {
        const response = await fetch('/api/requests/' + encodeURIComponent(req.UUID) + '/messages');
        if (!response.ok) return;
        const payload = await response.text();
        if (req.UUID !== selectedId || payload === lastMessagesPayload) return;
        lastMessagesPayload = payload;

        const messages = JSON.parse(payload) || [];
        const list = document.getElementById('messages');
        if (messages.length === 0) {
            list.innerHTML = '<li class="no-content">No messages yet</li>';
            return;
        }
        let note = '';
        if (req.Stream.Messages > messages.length) {
            note = '<li class="no-content messages-note">Showing the last ' + messages.length +
                ' of ' + req.Stream.Messages + ' messages</li>';
        }
        list.innerHTML = note + messages.slice().reverse().map(renderMessage).join('');
    } catch (err) {
        console.error('Failed to load messages:', err);
    }
}

function matchesFilter(req, query) {
    const status = req.StatusCode ? req.StatusCode + ' ' + Math.floor(req.StatusCode / 100) + 'xx' : 'pending';
    const text = req.Method + ' ' + req.URL + ' ' + status + (req.Stream ? ' websocket' : '') +
        (req.ReplayOf ? ' replay' : '') + (req.Error ? ' error' : '');
    return text.toLowerCase().includes(query);
}

function renderList() {
    const query = document.getElementById('filter').value.trim().toLowerCase();
    const matches = requestsData.filter(req => !query || matchesFilter(req, query)).reverse();
    const list = document.getElementById('requests');

    if (matches.length === 0) {
        const message = requestsData.length === 0 ? 'No requests yet' : 'No matching requests';
        list.innerHTML = '<li class="empty">' + message + '</li>';
        return;
    }

    list.innerHTML = matches.map(renderRequestItem).join('');
}

function renderRequestItem(req) {
    const time = new Date(req.Timestamp).toLocaleTimeString();
    const selected = req.UUID === selectedId ? ' selected' : '';
    const errorDot = req.Error ? '<span class="error-dot" title="Forwarding failed">&bull;</span>' : '';
    let wsBadge = '';
    if (req.Stream) {
        wsBadge = req.Stream.Open
            ? '<span class="ws-badge ws-open" title="WebSocket open">ws</span>'
            : '<span class="ws-badge ws-closed" title="WebSocket closed">ws</span>';
    }
    const replayBadge = req.ReplayOf
        ? '<span class="ws-badge replay-badge" title="Replay of an earlier request">replay</span>'
        : '';

    // The UUID comes from the server: read back from the attribute, never
    // spliced into the handler, where an entity-escaped quote would still end
    // the string.
    return '<li class="request-item' + selected + '" data-id="' + escapeHtml(req.UUID) + '"' +
        ' title="' + escapeHtml(req.URL) + '" onclick="selectRequest(this.dataset.id)">' +
        '<div class="request-path">' + escapeHtml(req.URL) + '</div>' +
        '<div class="request-meta">' +
        '<span class="status ' + getStatusClass(req.StatusCode) + '">' + (req.StatusCode || 'pending') + '</span>' +
        '<span class="method">' + escapeHtml(req.Method) + '</span>' +
        '<span class="duration" title="Time the local app took to respond / total time, including sending the response body">' + (req.StatusCode ? formatDurations(req) : '') + '</span>' +
        wsBadge +
        replayBadge +
        errorDot +
        '<span class="time">' + time + '</span>' +
        '</div>' +
        '</li>';
}

function selectRequest(id) {
    if (id !== selectedId) {
        selectedReq = null;
        selectedSummary = '';
        lastMessagesPayload = '';
        document.getElementById('messages').innerHTML = '';
    }
    selectedId = id;
    document.querySelectorAll('.request-item').forEach(item => {
        item.classList.toggle('selected', item.dataset.id === id);
    });
    loadSelected().then(refreshMessages);
}

// Fetches the selected request if its list entry changed since the last
// fetch, then shows it.
async function loadSelected() {
    const id = selectedId;
    const summary = requestsData.find(r => r.UUID === id);
    const key = JSON.stringify(summary);
    if (summary && key !== selectedSummary) {
        try {
            const response = await fetch('/api/requests/' + encodeURIComponent(id));
            const full = response.ok ? await response.json() : null;
            if (id !== selectedId) return;
            if (full) {
                selectedReq = full;
                selectedSummary = key;
            } else if (!selectedReq) {
                // Gone from the server already, as rows of a paused list can
                // be: show what the list still knows.
                selectedReq = summary;
            }
        } catch (err) {
            console.error('Failed to load request:', err);
        }
    }
    if (id === selectedId) renderDetails(Boolean(summary) && key === selectedSummary);
}

// Re-renders only when the selected request actually changed, so polling does not
// wipe text selection or reset scroll inside the details pane.
function renderDetails(inHistory) {
    const req = selectedReq;
    if (!req) {
        closeDetails();
        return;
    }
    document.getElementById('evictedNote').classList.toggle('hidden', inHistory);
    document.getElementById('evictedNoteText').textContent = selectedSummary
        ? 'No longer in the request history. Shown as last seen.'
        : 'No longer in the request history, so its headers and bodies are gone.';

    const payload = JSON.stringify(req);
    if (payload === lastDetailsPayload) return;
    lastDetailsPayload = payload;

    document.getElementById('detailsTitle').textContent = req.Method + ' ' + req.URL;

    // The server refuses these too; the button only says so up front.
    const replayButton = document.getElementById('replayButton');
    const storedBody = req.RequestBody ? atob(req.RequestBody).length : 0;
    let replayBlocked = '';
    if (!req.Done && !req.Stream) replayBlocked = 'The request is still in progress';
    else if (req.Stream) replayBlocked = 'WebSocket handshakes cannot be replayed';
    else if (req.RequestBodySize > storedBody || req.RequestBodyIncomplete) replayBlocked = 'Only the start of the body was stored';
    replayButton.disabled = Boolean(replayBlocked);
    replayButton.title = replayBlocked || 'Send this request to your local app again';

    const curlButton = document.getElementById('curlButton');
    let curlBlocked = replayBlocked;
    if (!curlBlocked && req.RequestBody && textBody(atob(req.RequestBody)) === null) {
        curlBlocked = 'Binary body cannot go into a shell command';
    }
    curlButton.disabled = Boolean(curlBlocked);
    curlButton.title = curlBlocked || 'Copy a curl command that sends this request to your local app';

    const errorSection = document.getElementById('errorSection');
    if (req.Error) {
        document.getElementById('errorReason').textContent = req.Error;
        errorSection.classList.remove('hidden');
    } else {
        errorSection.classList.add('hidden');
    }

    const isStream = Boolean(req.Stream);
    document.getElementById('streamSection').classList.toggle('hidden', !isStream);
    document.getElementById('messagesSection').classList.toggle('hidden', !isStream);
    document.getElementById('requestBodySection').classList.toggle('hidden', isStream);
    document.getElementById('responseBodySection').classList.toggle('hidden', isStream);
    if (isStream) {
        document.getElementById('streamInfo').innerHTML = formatStream(req);
    }

    const queryIndex = req.URL.indexOf('?');
    const query = queryIndex < 0 ? [] : [...new URLSearchParams(req.URL.slice(queryIndex + 1))];
    document.getElementById('queryParamsSection').classList.toggle('hidden', query.length === 0);
    document.getElementById('queryParams').innerHTML = formatRows(query);

    // Shown next to the raw body, which webhook signatures are computed over.
    const contentType = header(req.RequestHeaders, 'Content-Type');
    const isForm = !isStream && Boolean(req.RequestBody) &&
        contentType.split(';')[0].trim().toLowerCase() === 'application/x-www-form-urlencoded';
    document.getElementById('formDataSection').classList.toggle('hidden', !isForm);
    if (isForm) {
        const raw = atob(req.RequestBody);
        let html = formatRows([...new URLSearchParams(decodeUTF8(raw))]);
        if (req.RequestBodySize > raw.length || req.RequestBodyIncomplete) {
            html += '<div class="no-content">Truncated: the last field may be cut short</div>';
        }
        document.getElementById('formData').innerHTML = html;
    }

    document.getElementById('requestHeaders').innerHTML = formatHeaders(req.RequestHeaders);
    document.getElementById('responseHeaders').innerHTML = formatHeaders(req.ResponseHeaders);
    document.getElementById('requestBody').innerHTML = formatRequestBody(req);
    document.getElementById('responseBody').innerHTML = formatResponseBody(req);

    document.getElementById('detailsPanel').classList.add('visible');
    document.getElementById('detailsEmpty').classList.add('hidden');
}

function closeDetails() {
    selectedId = null;
    selectedReq = null;
    selectedSummary = '';
    lastDetailsPayload = '';
    lastMessagesPayload = '';
    document.getElementById('messages').innerHTML = '';
    document.querySelectorAll('.request-item').forEach(item => item.classList.remove('selected'));
    document.getElementById('detailsPanel').classList.remove('visible');
    document.getElementById('detailsEmpty').classList.remove('hidden');
}

// Pausing freezes the list, which otherwise shifts under the cursor every
// second while requests keep arriving.
function togglePause() {
    paused = !paused;
    const button = document.getElementById('pauseButton');
    button.textContent = paused ? 'Resume' : 'Pause';
    button.classList.toggle('active', paused);
    if (!paused) refresh();
}

async function countNewWhilePaused() {
    try {
        const status = await fetch('/api/status').then(r => r.json());
        if (!paused) return;
        const count = status.totalRequests - totalAtFetch;
        document.getElementById('pauseButton').textContent =
            count > 0 ? 'Resume (' + count.toLocaleString() + ' new)' : 'Resume';
    } catch (err) {
        console.error('Failed to count new requests:', err);
    }
}

// Single-quoted for a POSIX shell: each ' ends the quote, adds an escaped one,
// and reopens it.
function shellQuote(s) {
    return "'" + String(s).replace(/'/g, "'\\''") + "'";
}

// binary (one character per byte, as atob gives) as text, or null when it is
// not UTF-8 or holds a NUL, which no shell argument can carry.
function textBody(binary) {
    try {
        const text = new TextDecoder('utf-8', { fatal: true })
            .decode(Uint8Array.from(binary, c => c.charCodeAt(0)));
        return text.includes('\0') ? null : text;
    } catch {
        return null;
    }
}

// Left to curl: copied, the length goes stale once the body is edited, and a
// chunked header with a plain body breaks the request. Accept-Encoding becomes
// --compressed, so curl also decompresses what it prints.
const CURL_SKIPPED_HEADERS = ['content-length', 'transfer-encoding', 'accept-encoding'];

// A command that sends req to the local app as it arrived, Host and
// X-Forwarded-* included; through the tunnel the server would rewrite those.
function curlCommand(req) {
    let method = ' -X ' + (/^[A-Za-z]+$/.test(req.Method) ? req.Method : shellQuote(req.Method));
    if (req.Method === 'HEAD') method = ' -I'; // -X HEAD waits for a body that never comes
    else if (req.Method === 'GET' && !req.RequestBody) method = '';

    // -g: curl would otherwise expand [] and {} in the URL, as in ?filter[name]=x.
    const parts = ['curl -g' + method + ' ' + shellQuote(localURL.replace(/\/$/, '') + req.URL)];
    let compressed = false;
    for (const [name, values] of Object.entries(req.RequestHeaders || {})) {
        if (CURL_SKIPPED_HEADERS.includes(name.toLowerCase())) {
            compressed ||= name.toLowerCase() === 'accept-encoding';
            continue;
        }
        for (const value of values) parts.push('-H ' + shellQuote(name + ': ' + value));
    }
    if (compressed) parts.push('--compressed');
    if (req.RequestBody) parts.push('--data-raw ' + shellQuote(textBody(atob(req.RequestBody))));
    return parts.join(' \\\n  ');
}

async function copyCurl() {
    const button = document.getElementById('curlButton');
    try {
        await navigator.clipboard.writeText(curlCommand(selectedReq));
        button.textContent = 'Copied';
        setTimeout(() => { button.textContent = 'Copy as curl'; }, 1500);
    } catch (err) {
        console.error('Failed to copy:', err);
    }
}

// Sends the selected request to the local app again, then shows the replay.
async function replayRequest() {
    try {
        const response = await fetch('/api/requests/' + encodeURIComponent(selectedId) + '/replay', { method: 'POST' });
        if (!response.ok) {
            alert('Replay failed: ' + (await response.text()).trim());
            return;
        }
        const { id } = await response.json();
        await refresh();
        selectRequest(id);
    } catch (err) {
        console.error('Failed to replay:', err);
    }
}

async function clearRequests() {
    try {
        await fetch('/api/requests', { method: 'DELETE' });
        closeDetails();
        refresh();
    } catch (err) {
        console.error('Failed to clear:', err);
    }
}

async function refresh() {
    try {
        const status = await fetch('/api/status').then(r => r.json());
        document.getElementById('tunnelUrl').href = status.tunnelURL;
        document.getElementById('tunnelUrl').textContent = status.tunnelURL;
        localURL = status.localURL;

        const response = await fetch('/api/requests');
        const payload = await response.text();
        totalAtFetch = Number(response.headers.get('X-Total-Requests'));
        if (payload === lastRequestsPayload) return;
        lastRequestsPayload = payload;

        requestsData = JSON.parse(payload) || [];
        renderList();
        if (selectedId) await loadSelected();
        await refreshMessages();
    } catch (err) {
        console.error('Failed to refresh:', err);
    }
}

refresh();
setInterval(() => paused ? countNewWhilePaused() : refresh(), REFRESH_INTERVAL_MS);
