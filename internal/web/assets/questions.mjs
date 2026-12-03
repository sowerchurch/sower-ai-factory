export function questionCounts(questions) {
  const counts = { resolving: 0, needs_user: 0, answered: 0, cancelled: 0, expired: 0 };
  for (const question of questions || []) if (Object.hasOwn(counts, question.status)) counts[question.status]++;
  return counts;
}

export function answerFor(fields, draft) {
  const answer = {};
  for (const field of fields || []) {
    const entry = draft[field.key] || {};
    const custom = (entry.custom || '').trim();
    const value = field.type === 'multiselect'
      ? [...(entry.value || []), ...(custom ? [custom] : [])]
      : (entry.customSelected ? custom : (entry.value || ''));
    const count = value.length;
    if ((field.required && (!count || (field.type === 'string' && !value.trim()))) || (field.type === 'string' && count && ((field.minLength != null && count < field.minLength) || (field.maxLength != null && count > field.maxLength))) || (field.type === 'multiselect' && ((field.minItems != null && count < field.minItems) || (field.maxItems != null && count > field.maxItems)))) return { error: `Check your answer for “${field.title || field.key}”.` };
    answer[field.key] = value;
  }
  return { answer };
}
