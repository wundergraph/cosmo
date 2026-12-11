import { describe, expect, test } from 'vitest';
import {
  createSubgraph,
  normalizeString,
  normalizeSubgraphFailure,
  normalizeSubgraphSuccess,
  schemaToSortedNormalizedString,
} from '../../utils/utils';
import {
  CONTEXT,
  contextRouterCompatibilityVersionError,
  overrideDirectiveLabelArgumentWarning,
  POLICY,
  ROUTER_COMPATIBILITY_VERSION_ONE,
  ROUTER_COMPATIBILITY_VERSION_TWO,
  unsupportedDirectiveWarning,
} from '../../../src';
import {
  CONTEXT_DIRECTIVE,
  OVERRIDE_DIRECTIVE,
  POLICY_DIRECTIVE,
  SCHEMA_QUERY_DEFINITION,
} from '../utils/utils';

describe('Unsupported directives test', () => {
  test('that defining @context produces a warning', () => {
    const a = createSubgraph(
      'a',
      `
      type Query @context(name: "test") {
        a: ID 
      }
      `,
    );
    const { schema, warnings } = normalizeSubgraphSuccess(a, ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(schemaToSortedNormalizedString(schema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      ${CONTEXT_DIRECTIVE}
      
      type Query @context(name: "test") {
        a: ID 
      }
    `),
    );
    expect(warnings).toHaveLength(1);
    expect(warnings).toStrictEqual([
      unsupportedDirectiveWarning({
        directiveName: CONTEXT,
        subgraphName: 'a',
      }),
    ]);
  });

  test('that defining @fromContext is rejected under router compatibility version 1', () => {
    const a = createSubgraph(
      'a',
      `
      type Query {
        a(a: ID @fromContext(field: "test")): ID
      }
      `,
    );
    const { errors } = normalizeSubgraphFailure(a, ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toStrictEqual([
      contextRouterCompatibilityVersionError(
        'Query.a(a: ...)',
        'a context binding',
        ROUTER_COMPATIBILITY_VERSION_TWO,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      ),
    ]);
  });

  test('that manually defining scalar ContextFieldValue with @fromContext is rejected under router compatibility version 1', () => {
    const a = createSubgraph(
      'a',
      `
      scalar ContextFieldValue

      type Query {
        a(a: ID @fromContext(field: "test")): ID
      }
      `,
    );
    const { errors } = normalizeSubgraphFailure(a, ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toStrictEqual([
      contextRouterCompatibilityVersionError(
        'Query.a(a: ...)',
        'a context binding',
        ROUTER_COMPATIBILITY_VERSION_TWO,
        ROUTER_COMPATIBILITY_VERSION_ONE,
      ),
    ]);
  });

  test('that defining @policy produces a warning', () => {
    const a = createSubgraph(
      'a',
      `
      type Query {
        a: ID @policy(policies: [["test:test"]])
      }
      `,
    );
    const { schema, warnings } = normalizeSubgraphSuccess(a, ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(schemaToSortedNormalizedString(schema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      ${POLICY_DIRECTIVE}
      
      type Query {
        a: ID @policy(policies: [["test:test"]])
      }
      
      scalar federation__Policy
    `),
    );
    expect(warnings).toHaveLength(1);
    expect(warnings).toStrictEqual([
      unsupportedDirectiveWarning({
        directiveName: POLICY,
        subgraphName: 'a',
      }),
    ]);
  });

  test('that manually defining federation__Policy definition does not duplicate the definition', () => {
    const a = createSubgraph(
      'a',
      `
      type Query {
        a: ID @policy(policies: [["test:test"]])
      }
      
      scalar federation__Policy
      `,
    );
    const { schema, warnings } = normalizeSubgraphSuccess(a, ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(schemaToSortedNormalizedString(schema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      ${POLICY_DIRECTIVE}
      
      type Query {
        a: ID @policy(policies: [["test:test"]])
      }
      
      scalar federation__Policy
    `),
    );
    expect(warnings).toHaveLength(1);
    expect(warnings).toStrictEqual([
      unsupportedDirectiveWarning({
        directiveName: POLICY,
        subgraphName: 'a',
      }),
    ]);
  });

  test('that providing a value to an @override label argument produces a warning', () => {
    const a = createSubgraph(
      'a',
      `
      type Query {
        a: ID @override(from: "b", label: "test")
      }
      `,
    );
    const { schema, warnings } = normalizeSubgraphSuccess(a, ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(schemaToSortedNormalizedString(schema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      ${OVERRIDE_DIRECTIVE}
      
      type Query {
        a: ID @override(from: "b", label: "test")
      }
    `),
    );
    expect(warnings).toHaveLength(1);
    expect(warnings).toStrictEqual([
      overrideDirectiveLabelArgumentWarning({
        coords: 'Query.a',
        subgraphName: 'a',
      }),
    ]);
  });
});
