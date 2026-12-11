import { expect, test } from 'vitest';
import { variablesTemplate } from '@/components/playground/prompt-to-query-panel';

test('that a variables schema with two properties yields a JSON object with both keys set to null', () => {
  const variablesSchema = JSON.stringify({
    type: 'object',
    properties: { first: { type: 'integer' }, customerId: { type: 'string' } },
  });

  expect(JSON.parse(variablesTemplate(variablesSchema))).toEqual({ first: null, customerId: null });
});

test('that a variables schema with no properties yields an empty string', () => {
  expect(variablesTemplate(JSON.stringify({ type: 'object' }))).toBe('');
});

test('that a variables schema that is an invalid JSON string yields an empty string', () => {
  expect(variablesTemplate('{not json')).toBe('');
});
