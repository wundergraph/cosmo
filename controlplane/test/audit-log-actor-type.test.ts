import { describe, expect, test } from 'vitest';
import { auditActorType } from '../src/core/repositories/AuditLogRepository.js';

describe('Audit log actor type', () => {
  test('A request made with an API key is recorded with the api_key actor type', () => {
    expect(auditActorType({ auth: 'api_key', isActingAsStaff: false })).toBe('api_key');
  });

  test('A request made by a WunderGraph staff member outside the WunderGraph organization is recorded with the staff actor type', () => {
    expect(auditActorType({ auth: 'access_token', isActingAsStaff: true })).toBe('staff');
  });

  test('A request made by a member who is not acting as WunderGraph staff is recorded with the user actor type', () => {
    expect(auditActorType({ auth: 'cookie', isActingAsStaff: false })).toBe('user');
  });
});
