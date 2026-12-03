import { active, columns, currentPhase, stage } from './board.mjs';
import { questionCounts, answerFor } from './questions.mjs';

const $ = id => document.getElementById(id);
const state = { info: null, workflows: [], agents: [], runs: [], selected: null, run: null, events: [], cursor: 0, loading: true, busy: false, cancelling: false, timer: null, controller: null, generation: 0 };
const questionDrafts = new Map(), questionErrors = new Map(), questionSending = new Set(), questionAccepted = new Set();
const questionKey = (runId, id) => JSON.stringify([runId, id]);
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
  if (!state.busy && running) $('form-message').textContent = 'A task is already active. Wait for it to finish or cancel it.';
  else if (!state.busy && $('form-message').textContent.startsWith('A task is already active.')) $('form-message').textContent = '';
}
function renderInfo() {
  $('project-dir').textContent = state.info?.project_dir || 'Unavailable';
  const runtime = state.info?.opencode, ready = runtime?.ready;
  $('connection').className = `connection ${ready ? 'ready' : 'bad'}`;
  $('connection').replaceChildren(el('span', 'dot'), document.createTextNode(ready ? 'OpenCode ready' : 'OpenCode unavailable'));
  $('opencode-warning-text').textContent = `OpenCode is unavailable: ${state.info?.opencode?.error || 'Check your OpenCode installation and configuration.'} Run history remains available; quality can run when its commands are configured.`;
  show($('opencode-warning'), !ready);
  const team = $('runtime-team'); clear(team);
  if (runtime?.agent) team.append(el('p', 'muted', `Runtime agent: ${runtime.agent}`));
  if (runtime?.plugin) team.append(el('p', 'muted', `Plugin: ${runtime.plugin}`));
  if (Array.isArray(runtime?.subagents) && runtime.subagents.length) team.append(el('p', 'muted', `Registered specialists: ${runtime.subagents.join(', ')}`));
  else team.append(el('p', 'muted', 'No registered specialists reported.'));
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
  const signature = JSON.stringify([state.selected, state.runs.map(run => [run.id, run.prompt, run.workflow, run.status, run.created_at, run.updated_at, run.phases, run.runtime_agent, run.questions])]);
  if (signature === historySignature) return;
  historySignature = signature;
  const list = $('run-list'); const focused = list.contains(document.activeElement) ? document.activeElement.dataset.runId : null;
  clear(list); $('run-count').textContent = `${state.runs.length} ${state.runs.length === 1 ? 'TASK' : 'TASKS'}`;
  $('board-message').textContent = state.runs.length ? '' : 'No tasks yet. Start one to see it on the board.';
  for (const [key, title] of columns) {
    const runs = state.runs.filter(run => stage(run) === key);
    const column = el('section', `board-column column-${key}`), heading = el('h3', 'column-heading');
    heading.append(el('span', '', title), el('span', 'column-count', String(runs.length))); column.append(heading);
    const cards = el('div', 'column-cards');
    if (!runs.length) cards.append(el('p', 'column-empty', 'No tasks'));
    for (const run of runs) {
      const phase = currentPhase(run);
      const button = el('button', `task-card${state.selected === run.id ? ' selected' : ''}`); button.type = 'button'; button.dataset.runId = run.id;
      button.setAttribute('aria-pressed', String(state.selected === run.id));
      const top = el('span', 'task-top'); top.append(el('span', 'task-workflow', state.workflows.find(w => w.name === run.workflow)?.title || run.workflow || 'Workflow unavailable'), badge(run.status));
      const phaseText = phase ? `${phase.name || 'Unnamed phase'}${phase.owner ? ` · contract: ${phase.owner}` : ''}${phase.attempt > 1 ? ` · attempt ${phase.attempt}` : ''}` : 'No phase recorded';
      button.append(top, el('span', 'task-title', run.prompt || 'No brief provided'), el('span', 'task-phase', phaseText));
      const counts = questionCounts(run.questions);
      const questionSummary = [counts.resolving && `${counts.resolving} checking`, counts.needs_user && `${counts.needs_user} need input`, counts.answered && `${counts.answered} answered`, counts.cancelled && `${counts.cancelled} cancelled`, counts.expired && `${counts.expired} expired`].filter(Boolean).join(' · ');
      if (questionSummary) button.append(el('span', 'question-badge', `Questions: ${questionSummary}`));
      if (run.runtime_agent) button.append(el('span', 'task-phase', `Runtime: ${run.runtime_agent}`));
      button.append(el('span', 'task-date', date(run.updated_at || run.created_at)));
      button.addEventListener('click', () => selectRun(run.id)); cards.append(button);
    }
    column.append(cards); list.append(column);
  }
  if (focused) [...list.querySelectorAll('button[data-run-id]')].find(button => button.dataset.runId === focused)?.focus({ preventScroll: true });
}
function badge(status) { const node = el('span', 'status', status === 'waiting_for_connection' ? 'Waiting for connection' : status || 'unknown'); node.classList.add(String(status || 'unknown').toLowerCase().replace(/[^a-z0-9-]/g, '-')); return node; }
function reportItem(parent, label, value) { if (value === undefined || value === null || value === '' || (Array.isArray(value) && !value.length)) return; const item = el('div', 'report-item'); item.append(el('strong', '', label), el('pre', '', pretty(value))); parent.append(item); }
function renderQuestions(root, run) {
  if (!run.questions?.length) return;
  const section = el('section', 'detail-section'); section.append(el('div', 'detail-label', 'QUESTIONS'));
  for (const question of run.questions) {
    const key = questionKey(run.id, question.id), card = el('article', 'question-card');
    if (question.status !== 'needs_user' && questionAccepted.has(key)) { questionAccepted.delete(key); questionDrafts.delete(key); }
    const heading = el('div', 'question-heading'); heading.append(el('h3', '', question.form?.title || 'Question'), badge(question.status)); card.append(heading);
    card.append(el('p', 'field-help', `From session: ${question.session_id || 'Unknown'}${question.phase_id ? ` · Phase: ${question.phase_id}` : ''}`));
    if (question.resolver_session) card.append(el('p', 'field-help', `Resolver session: ${question.resolver_session}`));
    if (question.review_session) card.append(el('p', 'field-help', `Review session: ${question.review_session}`));
    if (question.status === 'resolving') card.append(el('p', 'question-status', 'Checking for an answer. The task is waiting.'));
    if (question.status === 'needs_user') card.append(el('p', 'question-status', 'Your input is needed. The task is waiting.'));
    if (question.category) reportItem(card, 'Category', question.category);
    reportItem(card, 'Investigation plan', question.plan);
    reportItem(card, 'Cited evidence', question.evidence);
    reportItem(card, 'Checks actually performed', question.checks);
    reportItem(card, 'Resolution notes', question.reason);
    reportItem(card, 'Unknowns', question.unknowns);
    const fields = question.form?.fields || [];
    if (question.status === 'needs_user') {
      const draft = questionDrafts.get(key) || {}; questionDrafts.set(key, draft);
      const form = el('form', 'question-form');
      fields.forEach((field, index) => {
        const entry = draft[field.key] ||= { value: field.type === 'multiselect' ? [] : '', custom: '', customSelected: false };
        const group = el('fieldset', 'question-field'); group.append(el('legend', '', `${field.title || field.key}${field.required ? ' (required)' : ''}`));
        if (field.description) group.append(el('p', 'field-help', field.description));
        const options = Array.isArray(field.options) ? field.options : [];
        const name = `question-${question.id}-${index}`;
        const addOption = (option, optionIndex) => {
          const label = el('label', 'question-option'), input = document.createElement('input');
          input.type = field.type === 'multiselect' ? 'checkbox' : 'radio'; input.name = name; input.value = option.value;
          input.dataset.focusKey = `${key}:${index}:option:${optionIndex}`;
          input.checked = field.type === 'multiselect' ? entry.value.includes(option.value) : !entry.customSelected && entry.value === option.value;
          input.addEventListener('change', () => { if (field.type === 'multiselect') entry.value = input.checked ? [...entry.value, option.value] : entry.value.filter(value => value !== option.value); else { entry.value = option.value; entry.customSelected = false; } });
          label.append(input, el('span', '', option.label || option.value)); if (option.description) label.append(el('span', 'field-help', option.description)); group.append(label);
        };
        options.forEach(addOption);
        if (!options.length && field.type === 'string') {
          const input = document.createElement('textarea'); input.rows = 2; input.value = entry.value; input.setAttribute('aria-label', field.title || field.key); input.dataset.focusKey = `${key}:${index}:text`; input.addEventListener('input', () => { entry.value = input.value; }); group.append(input);
        } else if (field.custom) {
          let customRadio;
          if (field.type === 'string') {
            const label = el('label', 'question-option'), radio = document.createElement('input'); customRadio = radio; radio.type = 'radio'; radio.name = name; radio.checked = entry.customSelected; radio.dataset.focusKey = `${key}:${index}:custom-radio`; radio.addEventListener('change', () => { entry.customSelected = true; }); label.append(radio, el('span', '', 'Other')); group.append(label);
          }
          const label = el('label', 'question-custom', field.type === 'multiselect' ? 'Other answer (optional)' : 'Other answer'); const input = document.createElement('input'); input.type = 'text'; input.value = entry.custom; input.dataset.focusKey = `${key}:${index}:custom`; input.addEventListener('input', () => { entry.custom = input.value; if (customRadio) { entry.customSelected = true; customRadio.checked = true; } }); label.append(input); group.append(label);
        }
        form.append(group);
      });
      const message = el('p', 'question-message', questionErrors.get(key) || ''); message.setAttribute('role', 'status'); message.setAttribute('aria-live', 'polite'); form.append(message);
      const submit = el('button', 'primary-button', questionSending.has(key) ? 'Sending…' : questionAccepted.has(key) ? 'Answer sent; waiting for update…' : 'Send answer'); submit.type = 'submit'; submit.disabled = questionSending.has(key) || questionAccepted.has(key); form.append(submit);
      form.addEventListener('submit', event => { event.preventDefault(); submitQuestion(run.id, question, draft); }); card.append(form);
    } else {
      for (const field of fields) { const item = el('div', 'report-item'); item.append(el('strong', '', field.title || field.key)); const details = [field.description, ...(field.options || []).map(option => `${option.label || option.value}${option.description ? ` — ${option.description}` : ''}`)].filter(Boolean).join('\n'); if (details) item.append(el('pre', '', details)); card.append(item); }
      if (question.answer) reportItem(card, `Answer · ${question.answered_by === 'resolver' ? 'resolver' : question.answered_by === 'user' ? 'you' : 'unknown'}`, question.answer);
    }
    if (questionErrors.has(key) && question.status !== 'needs_user') { const message = el('p', 'question-message', questionErrors.get(key)); message.setAttribute('role', 'status'); card.append(message); }
    section.append(card);
  }
  root.append(section);
}
async function submitQuestion(runId, question, draft) {
  const key = questionKey(runId, question.id); if (questionSending.has(key) || questionAccepted.has(key)) return;
  const result = answerFor(question.form?.fields, draft);
  if (result.error) { questionErrors.set(key, result.error); renderDetail(); return; }
  questionErrors.delete(key); questionSending.add(key); renderDetail();
  try {
    const response = await fetch(`/api/runs/${encodeURIComponent(runId)}/questions/${encodeURIComponent(question.id)}/answer`, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Sower-Factory': '1' }, body: JSON.stringify({ answer: result.answer }) });
    if (!response.ok) { let body; try { body = await response.json(); } catch {} throw new Error(response.status === 409 ? 'This question is no longer awaiting your answer. Refreshing its status; your draft is kept.' : body?.error || `Could not send answer (${response.status}).`); }
    questionAccepted.add(key); questionErrors.delete(key);
  } catch (error) { questionErrors.set(key, error.message || 'Could not send answer. Your draft is kept.'); }
  finally { questionSending.delete(key); if (state.selected === runId) { renderDetail(); await refresh(); } }
}
function renderDetail() {
  const root = $('run-detail');
  const focused = root.contains(document.activeElement) ? document.activeElement : null;
  const focusKey = focused?.dataset.focusKey, selection = focusKey && typeof focused.selectionStart === 'number' ? [focused.selectionStart, focused.selectionEnd] : null;
  // Preserve open phase disclosures across polling renders.
  const open = new Set([...root.querySelectorAll('details[open]')].map(node => node.dataset.phase));
  clear(root); const run = state.run;
  if (!run) { root.append(el('p', 'empty-small', 'Loading task details…')); return; }
  const top = el('div', 'detail-top'), title = el('div'); title.append(el('h3', '', state.workflows.find(w => w.name === run.workflow)?.title || run.workflow), el('div', 'run-id', `${run.id} · ${date(run.created_at)}`)); top.append(title, badge(run.status)); root.append(top);
  root.append(el('div', 'brief', run.prompt || 'No brief provided.'));
  if (run.runtime_agent) root.append(el('p', 'field-help', `Runtime agent: ${run.runtime_agent}`));
  if (run.status === 'waiting_for_connection') {
    const connection = run.connection || {};
    const details = [connection.attempt != null && `Attempt ${connection.attempt}`, connection.next_retry_at && `Next retry: ${date(connection.next_retry_at)}`].filter(Boolean).join(' · ');
    const notice = el('div', 'connection-notice'); notice.append(el('strong', '', 'Waiting for connection'), el('p', '', 'The task is retained while connection is retried.'));
    if (details) notice.append(el('p', '', details));
    if (connection.error) notice.append(el('p', '', connection.error));
    root.append(notice);
  }
  if (run.error) root.append(el('p', 'error-text', run.error));
  const actions = el('div', 'detail-actions');
  if (active(run.status)) { const cancel = el('button', 'secondary-button', state.cancelling ? 'Cancelling…' : 'Cancel task'); cancel.type = 'button'; cancel.disabled = state.cancelling; cancel.addEventListener('click', cancelRun); actions.append(cancel); }
  if (run.artifact_dir) actions.append(el('span', 'field-help', `Artifacts: ${text(run.artifact_dir, 500)}`)); root.append(actions);
  renderQuestions(root, run);
  const phases = el('section', 'detail-section'); phases.append(el('div', 'detail-label', 'PHASES & REPORTS'));
  if (!run.phases?.length) phases.append(el('p', 'empty-small', active(run.status) ? 'Run started. Waiting for the first phase to start.' : 'No phases recorded.'));
  for (const phase of run.phases || []) {
    const detail = el('details', 'phase'); detail.dataset.phase = phase.id; detail.open = open.has(phase.id);
    const summary = el('summary'); summary.append(el('span', 'phase-name', phase.name || phase.id), el('span', 'phase-owner', phase.owner ? `Contract: ${phase.owner}` : ''), badge(phase.status)); detail.append(summary);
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
  if (focusKey) { const target = [...root.querySelectorAll('[data-focus-key]')].find(node => node.dataset.focusKey === focusKey); if (target) { target.focus({ preventScroll: true }); if (selection) target.setSelectionRange(...selection); } }
}
async function selectRun(id) { state.controller?.abort(); state.controller = null; state.selected = id; state.run = null; state.events = []; state.cursor = 0; state.generation++; show($('detail-panel'), true); renderHistory(); renderDetail(); await refresh(); }
async function refresh() {
  if (state.controller || document.hidden) return;
  const controller = new AbortController(); state.controller = controller; const generation = state.generation, id = state.selected;
  try {
    const runs = await api('/api/runs', { signal: controller.signal });
    if (generation !== state.generation) return;
    state.runs = Array.isArray(runs) ? runs : []; renderHistory(); $('board-message').textContent = state.runs.length ? '' : 'No tasks yet. Start one to see it on the board.'; updateForm();
    if (id) {
      const [run, page] = await Promise.all([api(`/api/runs/${encodeURIComponent(id)}`, { signal: controller.signal }), api(`/api/runs/${encodeURIComponent(id)}/events?after=${state.cursor}`, { signal: controller.signal })]);
      if (generation !== state.generation) return;
      const changed = JSON.stringify(state.run) !== JSON.stringify(run) || state.cursor !== (page.cursor ?? state.cursor);
      state.run = run; state.events.push(...(page.events || [])); state.events = state.events.slice(-100); state.cursor = page.cursor ?? state.cursor; if (changed) renderDetail(); updateForm();
      if (page.has_more) { clearTimeout(state.timer); state.timer = setTimeout(tick, 0); }
    }
    setError('');
  } catch (error) { if (error.name !== 'AbortError') { setError(`Could not refresh the workspace: ${error.message}`); if (!state.runs.length) $('board-message').textContent = 'Tasks could not be loaded. Try reconnecting.'; } }
  finally { if (state.controller === controller) state.controller = null; if (!document.hidden && !state.timer) state.timer = setTimeout(tick, 1000); }
}
function tick() { state.timer = null; refresh(); }
async function initialize() {
  state.loading = true; updateForm(); setError('');
  try {
    const [info, workflows, agents] = await Promise.all([api('/api/info'), api('/api/workflows'), api('/api/agents')]);
    state.info = info; state.workflows = workflows || []; state.agents = agents || []; state.loading = false; renderInfo(); renderOptions(); await refresh();
  } catch (error) { state.loading = false; setError(`Could not connect to the factory: ${error.message}`); $('board-message').textContent = 'Tasks could not be loaded. Try reconnecting.'; $('connection').className = 'connection bad'; $('connection').replaceChildren(el('span', 'dot'), document.createTextNode('Connection error')); updateForm(); }
}
$('workflow').addEventListener('change', updateForm);
$('retry').addEventListener('click', initialize);
$('check-opencode').addEventListener('click', initialize);
$('close-detail').addEventListener('click', () => { const id = state.selected; state.controller?.abort(); state.controller = null; state.generation++; state.selected = null; state.run = null; state.events = []; state.cursor = 0; show($('detail-panel'), false); renderHistory(); [...$('run-list').querySelectorAll('button[data-run-id]')].find(button => button.dataset.runId === id)?.focus(); refresh(); });
$('run-form').addEventListener('submit', async event => {
  event.preventDefault(); if ($('start').disabled) return;
  state.busy = true; $('form-message').textContent = ''; updateForm();
  const body = { workflow: $('workflow').value, prompt: $('prompt').value.trim() }; if (body.workflow === 'prompt' && $('agent').value) body.agent = $('agent').value;
  try { const run = await api('/api/runs', { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Sower-Factory': '1' }, body: JSON.stringify(body) }); $('form-message').textContent = 'Task started. Follow its stages on the board.'; await selectRun(run.id); }
  catch (error) { $('form-message').textContent = error.message; await refresh(); }
  finally { state.busy = false; updateForm(); }
});
async function cancelRun() { if (!state.selected || state.cancelling) return; state.cancelling = true; renderDetail(); try { await api(`/api/runs/${encodeURIComponent(state.selected)}/cancel`, { method: 'POST', headers: { 'X-Sower-Factory': '1' } }); await refresh(); } catch (error) { setError(`Could not cancel the run: ${error.message}`); } finally { state.cancelling = false; renderDetail(); } }
document.addEventListener('visibilitychange', () => { if (document.hidden) { clearTimeout(state.timer); state.timer = null; state.controller?.abort(); } else { clearTimeout(state.timer); state.timer = null; refresh(); } });
initialize();
