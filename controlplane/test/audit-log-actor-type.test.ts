import { describe, expect, test } from 'vitest';
import { auditActorType } from '../src/core/repositories/AuditLogRepository.js';

describe('Audit log actor type', () => {
  test('A request made with an API key is recorded with the api_key actor type', () => {
    expect(auditActorType({ auth: 'api_key' })).toBe('api_key');
  });

  test('A request made by a member of the organization is recorded with the user actor type', () => {
    expect(auditActorType({ auth: 'cookie' })).toBe('user');
  });
});
