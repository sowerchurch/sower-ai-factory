const $ = id => document.getElementById(id);
const state = { info: null, workflows: [], agents: [], runs: [], selected: null, run: null, events: [], cursor: 0, loading: true, busy: false, cancelling: false, timer: null, controller: null, generation: 0 };
const active = status => ['queued', 'pending', 'running', 'cancelling', 'starting'].includes(String(status || '').toLowerCase());
const text = (value, max = 4000) => { const s = String(value ?? ''); return s.length > max ? `${s.slice(0, max)}…` : s; };
const el = (tag, className, value) => { const node = document.createElement(tag); if (className) node.className = className; if (value !== undefined) node.textContent = text(value); return node; };
const clear = node => node.replaceChildren();
const show = (node, visible) => node.classList.toggle('hidden', !visible);
const date = value => { const d = new Date(value); return Number.isNaN(d.getTime()) ? '—' : d.toLocaleString(undefined, { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' }); };
const pretty = value => { try { return text(typeof value === 'string' ? value : JSON.stringify(value, null, 2), 12000); } catch { return '[Unable to display]'; } };
async function api(path, options = {}) {
  const response = await fetch(path, options);
  let body; try { body = await response.json(); } catch { throw new Error(`Unexpected response (${response.status}).`); }
  if (!response.ok) throw new Error(body?.error || `Request failed (${response.status}).`);
  return body;
}
function setError(message) { $('global-error-text').textContent = message; show($('global-error'), !!message); }
function selectedWorkflow() { return state.workflows.find(w => w.name === $('workflow').value); }
function updateForm() {
  const workflow = selectedWorkflow();
  $('workflow-description').textContent = workflow?.description || 'Choose how the factory should approach this work.';
  const warnings = [];
  if (workflow?.commits) warnings.push('This workflow makes local commits. It does not publish remotely.');
  if (workflow?.needs_tests && !state.info?.test_command) warnings.push('Configure a test command with --test-command before starting this workflow.');
  if (workflow?.needs_quality && !state.info?.quality_command) warnings.push('Configure a quality command with --quality-command before starting this workflow.');
  $('workflow-warning').textContent = warnings.join(' '); show($('workflow-warning'), warnings.length > 0);
  const isQuality = workflow?.name === 'quality';
  $('prompt').required = !isQuality; show($('prompt-optional'), isQuality);
  const picker = workflow?.name === 'prompt'; show($('agent-field'), picker);
  const running = state.runs.some(run => active(run.status)) || (state.run && active(state.run.status));
  $('start').disabled = state.loading || state.busy || !workflow || (workflow.name !== 'quality' && !state.info?.opencode?.ready) || running || (workflow.needs_tests && !state.info?.test_command) || (workflow.needs_quality && !state.info?.quality_command);
  if (!state.busy && running) $('form-message').textContent = 'A run is already active. Wait for it to finish or cancel it.';
  else if (!state.busy && $('form-message').textContent.startsWith('A run is already active.')) $('form-message').textContent = '';
}
function renderInfo() {
  $('project-dir').textContent = state.info?.project_dir || 'Unavailable';
  const ready = state.info?.opencode?.ready;
  $('connection').className = `connection ${ready ? 'ready' : 'bad'}`;
  $('connection').replaceChildren(el('span', 'dot'), document.createTextNode(ready ? 'OpenCode ready' : 'OpenCode unavailable'));
  $('opencode-warning-text').textContent = `OpenCode is unavailable: ${state.info?.opencode?.error || 'Check your OpenCode installation and configuration.'} Run history remains available; quality can run when its commands are configured.`;
  show($('opencode-warning'), !ready);
}
function renderOptions() {
  const previous = $('workflow').value; clear($('workflow'));
  for (const w of state.workflows) { const option = el('option', '', w.title || w.name); option.value = w.name; $('workflow').append(option); }
  if (state.workflows.some(w => w.name === previous)) $('workflow').value = previous;
  $('workflow').disabled = !state.workflows.length;
  const previousAgent = $('agent').value; clear($('agent'));
  for (const agent of state.agents) { const option = el('option', '', agent.name); option.value = agent.name; $('agent').append(option); }
  if (state.agents.some(a => a.name === previousAgent)) $('agent').value = previousAgent;
  else if (state.agents.some(a => a.name === 'builder')) $('agent').value = 'builder';
  const list = $('agents'); clear(list);
  state.agents.forEach((agent, index) => { const row = el('div', 'agent-row'); row.append(el('span', 'agent-number', String(index + 1).padStart(2, '0')), el('span', 'agent-name', agent.name), el('span', 'agent-purpose', agent.purpose)); list.append(row); });
  if (!state.agents.length) list.append(el('p', 'muted', 'No roles available.'));
  updateForm();
}
let historySignature = null;
function renderHistory() {
  const signature = JSON.stringify([state.selected, state.runs.map(run => [run.id, run.prompt, run.workflow, run.status, run.created_at, run.updated_at])]);
  if (signature === historySignature) return;
  historySignature = signature;
  const list = $('run-list'); clear(list); $('run-count').textContent = `${state.runs.length} ${state.runs.length === 1 ? 'RUN' : 'RUNS'}`;
  if (!state.runs.length) { list.append(el('p', 'empty-small', 'No runs yet. Your work will appear here.')); return; }
  for (const run of state.runs) {
    const button = el('button', `history-button${state.selected === run.id ? ' selected' : ''}`); button.type = 'button';
    button.setAttribute('aria-pressed', String(state.selected === run.id));
    const meta = el('span', 'history-meta'); meta.append(el('span', '', date(run.created_at)), el('span', '', run.status));
    button.append(el('span', 'history-title', run.prompt || run.workflow), meta); button.addEventListener('click', () => selectRun(run.id)); list.append(button);
  }
}
function badge(status) { const node = el('span', 'status', status || 'unknown'); node.classList.add(String(status || 'unknown').toLowerCase().replace(/[^a-z0-9-]/g, '-')); return node; }
function reportItem(parent, label, value) { if (value === undefined || value === null || value === '' || (Array.isArray(value) && !value.length)) return; const item = el('div', 'report-item'); item.append(el('strong', '', label), el('pre', '', pretty(value))); parent.append(item); }
function renderDetail() {
  const root = $('run-detail');
  // Preserve open phase disclosures across polling renders.
  const open = new Set([...root.querySelectorAll('details[open]')].map(node => node.dataset.phase));
  clear(root); const run = state.run;
  if (!run) { const empty = el('div', 'empty-state'); empty.append(el('span', 'empty-symbol', '✳'), el('h3', '', state.selected ? 'Loading run…' : 'Good work starts here.'), el('p', '', state.selected ? 'Getting the latest details.' : 'Start a run or choose one from your history to see its progress.')); root.append(empty); return; }
  const top = el('div', 'detail-top'), title = el('div'); title.append(el('h3', '', state.workflows.find(w => w.name === run.workflow)?.title || run.workflow), el('div', 'run-id', `${run.id} · ${date(run.created_at)}`)); top.append(title, badge(run.status)); root.append(top);
  root.append(el('div', 'brief', run.prompt || 'No brief provided.'));
  if (run.error) root.append(el('p', 'error-text', run.error));
  const actions = el('div', 'detail-actions');
  if (active(run.status)) { const cancel = el('button', 'secondary-button', state.cancelling ? 'Cancelling…' : 'Cancel run'); cancel.type = 'button'; cancel.disabled = state.cancelling; cancel.addEventListener('click', cancelRun); actions.append(cancel); }
  if (run.artifact_dir) actions.append(el('span', 'field-help', `Artifacts: ${text(run.artifact_dir, 500)}`)); root.append(actions);
  const phases = el('section', 'detail-section'); phases.append(el('div', 'detail-label', 'PHASES & REPORTS'));
  if (!run.phases?.length) phases.append(el('p', 'empty-small', active(run.status) ? 'Run started. Waiting for the first phase to start.' : 'No phases recorded.'));
  for (const phase of run.phases || []) {
    const detail = el('details', 'phase'); detail.dataset.phase = phase.id; detail.open = open.has(phase.id);
    const summary = el('summary'); summary.append(el('span', 'phase-name', phase.name || phase.id), el('span', 'phase-owner', phase.owner || ''), badge(phase.status)); detail.append(summary);
    const content = el('div', 'phase-content'); if (phase.description) content.append(el('p', '', phase.description)); if (phase.error) content.append(el('p', 'error-text', phase.error));
    if (phase.attempt) reportItem(content, 'Attempt', phase.attempt);
    for (const check of phase.checks || []) reportItem(content, `Check: ${check.name} · ${check.passed ? 'passed' : 'failed'}`, [check.command && `Command: ${check.command}`, check.exit_code != null && `Exit code: ${check.exit_code}`, check.duration_seconds != null && `Duration: ${check.duration_seconds}s`, check.detail, check.artifact].filter(value => value !== false && value != null && value !== '').join('\n'));
    if (phase.envelope) for (const [key, value] of Object.entries(phase.envelope)) reportItem(content, key.replaceAll('_', ' '), value);
    detail.append(content); phases.append(detail);
  }
  root.append(phases);
  const events = el('section', 'detail-section'); events.append(el('div', 'detail-label', 'EVENTS & COMMANDS'));
  if (!state.events.length) events.append(el('p', 'empty-small', 'No events recorded yet.'));
  for (const event of state.events.slice(-100).reverse()) { const row = el('div', 'event'), header = el('div', 'event-header'); header.append(el('strong', '', event.name || event.type), el('span', '', event.type), el('span', '', date(event.time))); if (event.phase_id) header.append(el('span', '', event.phase_id)); row.append(header); if (event.payload && Object.keys(event.payload).length) row.append(el('pre', '', pretty(event.payload))); events.append(row); }
  if (state.events.length >= 100) events.append(el('p', 'empty-small', 'Showing the most recent 100 events.'));
  root.append(events);
}
async function selectRun(id) { state.selected = id; state.run = null; state.events = []; state.cursor = 0; state.generation++; renderHistory(); renderDetail(); await refresh(); }
async function refresh() {
  if (state.controller || document.hidden) return;
  const controller = new AbortController(); state.controller = controller; const generation = state.generation, id = state.selected;
  try {
    const runs = await api('/api/runs', { signal: controller.signal });
    if (generation !== state.generation) return;
    state.runs = Array.isArray(runs) ? runs : []; renderHistory(); updateForm();
    if (id) {
      const [run, page] = await Promise.all([api(`/api/runs/${encodeURIComponent(id)}`, { signal: controller.signal }), api(`/api/runs/${encodeURIComponent(id)}/events?after=${state.cursor}`, { signal: controller.signal })]);
      if (generation !== state.generation) return;
      const changed = JSON.stringify(state.run) !== JSON.stringify(run) || state.cursor !== (page.cursor ?? state.cursor);
      state.run = run; state.events.push(...(page.events || [])); state.events = state.events.slice(-100); state.cursor = page.cursor ?? state.cursor; if (changed) renderDetail(); updateForm();
      if (page.has_more) { clearTimeout(state.timer); state.timer = setTimeout(tick, 0); }
    }
    setError('');
  } catch (error) { if (error.name !== 'AbortError') setError(`Could not refresh the workspace: ${error.message}`); }
  finally { if (state.controller === controller) state.controller = null; if (!document.hidden && !state.timer) state.timer = setTimeout(tick, 1000); }
}
function tick() { state.timer = null; refresh(); }
async function initialize() {
  state.loading = true; updateForm(); setError('');
  try {
    const [info, workflows, agents] = await Promise.all([api('/api/info'), api('/api/workflows'), api('/api/agents')]);
    state.info = info; state.workflows = workflows || []; state.agents = agents || []; state.loading = false; renderInfo(); renderOptions(); await refresh();
  } catch (error) { state.loading = false; setError(`Could not connect to the factory: ${error.message}`); $('connection').className = 'connection bad'; $('connection').replaceChildren(el('span', 'dot'), document.createTextNode('Connection error')); updateForm(); }
}
$('workflow').addEventListener('change', updateForm);
$('retry').addEventListener('click', initialize);
$('check-opencode').addEventListener('click', initialize);
$('run-form').addEventListener('submit', async event => {
  event.preventDefault(); if ($('start').disabled) return;
  state.busy = true; $('form-message').textContent = ''; updateForm();
  const body = { workflow: $('workflow').value, prompt: $('prompt').value.trim() }; if (body.workflow === 'prompt' && $('agent').value) body.agent = $('agent').value;
  try { const run = await api('/api/runs', { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Sower-Factory': '1' }, body: JSON.stringify(body) }); $('form-message').textContent = 'Run started. Follow its phases in the workspace.'; await selectRun(run.id); }
  catch (error) { $('form-message').textContent = error.message; await refresh(); }
  finally { state.busy = false; updateForm(); }
});
async function cancelRun() { if (!state.selected || state.cancelling) return; state.cancelling = true; renderDetail(); try { await api(`/api/runs/${encodeURIComponent(state.selected)}/cancel`, { method: 'POST', headers: { 'X-Sower-Factory': '1' } }); await refresh(); } catch (error) { setError(`Could not cancel the run: ${error.message}`); } finally { state.cancelling = false; renderDetail(); } }
document.addEventListener('visibilitychange', () => { if (document.hidden) { clearTimeout(state.timer); state.timer = null; state.controller?.abort(); } else { clearTimeout(state.timer); state.timer = null; refresh(); } });
initialize();
