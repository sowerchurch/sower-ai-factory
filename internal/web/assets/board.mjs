export const columns = [
  ['starting', 'Starting'], ['planning', 'Planning'], ['building', 'Building'],
  ['verifying', 'Verifying'], ['reviewing', 'Reviewing'], ['documenting', 'Documenting'],
  ['done', 'Done'], ['attention', 'Attention'], ['unknown', 'Unclassified']
];

export const active = status => ['queued', 'pending', 'running', 'waiting_for_connection', 'cancelling', 'starting'].includes(String(status || '').toLowerCase());

export function currentPhase(run) {
  const phases = Array.isArray(run?.phases) ? run.phases.filter(Boolean) : [];
  return [...phases].reverse().find(phase => phase.status === 'running') || phases.at(-1) || null;
}

export function stage(run) {
  const status = String(run?.status || '').toLowerCase();
  if (status === 'accepted') return 'done';
  if (['failed', 'cancelled', 'interrupted'].includes(status)) return 'attention';
  if (!active(status)) return 'unknown';
  const phase = currentPhase(run);
  if (!phase) return 'starting';
  const owner = String(phase.owner || '').toLowerCase();
  const name = String(phase.name || '').toLowerCase();
  if (owner === 'scout' || owner === 'planner') return 'planning';
  if (owner === 'builder') return 'building';
  if (owner === 'reviewer') return 'reviewing';
  if (owner === 'documenter') return 'documenting';
  if (owner === 'quality') return 'verifying';
  if (owner === 'git') {
    if (name === 'commit_plan') return 'planning';
    if (name === 'commit_build') return 'building';
    if (name === 'commit_docs' || name === 'changes') return 'documenting';
  }
  return 'unknown';
}
