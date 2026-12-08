import { randomUUID } from 'node:crypto';
import { describe, expect, test } from 'vitest';
import { RBACEvaluator } from '../src/core/services/RBACEvaluator.js';
import { createAPIKeyTestRBACEvaluator, createTestGroup, createTestRBACEvaluator } from '../src/core/test-util.js';

describe('RBAC Evaluator', () => {
  const orgAdmin = createTestGroup({ role: 'organization-admin' });
  const orgDeveloper = createTestGroup({ role: 'organization-developer' });
  const orgApiKeyManager = createTestGroup({ role: 'organization-apikey-manager' });
  const orgViewer = createTestGroup({ role: 'organization-viewer' });

  const namespaceAdmin = createTestGroup({ role: 'namespace-admin' });
  const namespaceViewer = createTestGroup({ role: 'namespace-viewer' });

  const graphAdmin = createTestGroup({ role: 'graph-admin' });
  const graphViewer = createTestGroup({ role: 'graph-viewer' });

  const subgraphAdmin = createTestGroup({ role: 'subgraph-admin' });
  const subgraphPublisher = createTestGroup({ role: 'subgraph-publisher' });
  const subgraphChecker = createTestGroup({ role: 'subgraph-checker' });
  const subgraphViewer = createTestGroup({ role: 'subgraph-viewer' });

  test('Should not have access to anything when no groups are provided', () => {
    const rbac = createTestRBACEvaluator();

    expect(rbac.groups).toHaveLength(0);
    expect(rbac.isApiKey).toBe(false);
    expect(rbac.isOrganizationAdmin).toBe(false);
    expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
    expect(rbac.isOrganizationApiKeyManager).toBe(false);
    expect(rbac.isOrganizationViewer).toBe(false);
    expect(rbac.canCreateNamespace).toBe(false);
    expect(rbac.canCreateContract(fakeNamespace())).toBe(false);
    expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
    expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
    expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(false);
    expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(false);
    expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(false);
    expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
    expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(false);
    expect(rbac.canOverrideCheckChanges(fakeTarget(), [fakeTarget()])).toBe(false);
    expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(false);
    expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
    expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(false);
    expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(false);
    expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(false);
    expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(false);
  });

  test('Should merge multiple groups', () => {
    const rbac = createTestRBACEvaluator(orgAdmin, createTestGroup({ role: 'graph-admin' }));

    expect(rbac.groups).toHaveLength(2);
    expect(rbac.isApiKey).toBe(false);
    expect(rbac.roles).toHaveLength(2);
    expect(rbac.roles.includes('organization-admin'));
    expect(rbac.roles.includes('graph-admin'));
  });

  test('Should merge groups and resources', () => {
    const id1 = randomUUID();
    const rbac = createTestRBACEvaluator(
      createTestGroup({ role: 'graph-admin', resources: [id1] }),
      createTestGroup({ role: 'graph-viewer', resources: [id1, randomUUID()] }),
      createTestGroup({ role: 'graph-viewer', resources: [id1, randomUUID()] }),
      createTestGroup({ role: 'subgraph-publisher', resources: [randomUUID()] }),
    );

    expect(rbac.groups).toHaveLength(4);
    expect(rbac.isApiKey).toBe(false);
    expect(rbac.roles).toHaveLength(3);
    expect(rbac.roles.includes('graph-admin'));
    expect(rbac.roles.includes('graph-viewer'));
    expect(rbac.roles.includes('subgraph-publisher'));
    expect(rbac.resources).toHaveLength(4);
    expect(rbac.resources.includes(id1));
  });

  describe('Merging a rule that grants a role everywhere with scoped rules of the same role', () => {
    test('A graph admin rule for every namespace keeps write access to every graph when another group grants graph admin for one namespace', () => {
      const ns = fakeNamespace();
      const rbac = createTestRBACEvaluator(graphAdmin, createTestGroup({ role: 'graph-admin', namespaces: [ns.id] }));

      expect(rbac.ruleFor('graph-admin')).toEqual({ namespaces: [], resources: [] });
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(true);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(true);
    });

    test('A subgraph publisher rule for every namespace keeps write access to every subgraph when another group grants subgraph publisher for one subgraph', () => {
      const rbac = createTestRBACEvaluator(
        subgraphPublisher,
        createTestGroup({ role: 'subgraph-publisher', resources: [fakeTarget().targetId] }),
      );

      expect(rbac.ruleFor('subgraph-publisher')).toEqual({ namespaces: [], resources: [] });
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(true);
    });

    test('A namespace admin rule for every namespace keeps write access to every namespace when another group grants namespace admin for one namespace', () => {
      const rbac = createTestRBACEvaluator(
        namespaceAdmin,
        createTestGroup({ role: 'namespace-admin', namespaces: [fakeNamespace().id] }),
      );

      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(true);
      expect(rbac.canCreateNamespace).toBe(true);
    });

    test('A check approver rule for every namespace keeps managing overrides in every namespace when another group grants check approver for one namespace', () => {
      const rbac = createTestRBACEvaluator(
        graphViewer,
        createTestGroup({ role: 'subgraph-check-approver' }),
        createTestGroup({ role: 'subgraph-check-approver', namespaces: [fakeNamespace().id] }),
      );
      const graph = fakeTarget();

      expect(rbac.canManageOverrides(graph)).toBe(true);
      expect(rbac.canOverrideCheckChanges(graph, [null])).toBe(true);
    });

    test('A graph viewer rule for every namespace does not widen a graph admin rule for one namespace', () => {
      const ns = fakeNamespace();
      const rbac = createTestRBACEvaluator(graphViewer, createTestGroup({ role: 'graph-admin', namespaces: [ns.id] }));

      expect(rbac.ruleFor('graph-viewer')).toEqual({ namespaces: [], resources: [] });
      expect(rbac.ruleFor('graph-admin')).toEqual({ namespaces: [ns.id], resources: [] });
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(true);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns.id }))).toBe(true);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
    });

    test('A subgraph admin rule for every namespace does not widen a check approver rule for one namespace', () => {
      const ns = fakeNamespace();
      const rbac = createTestRBACEvaluator(
        graphViewer,
        subgraphAdmin,
        createTestGroup({ role: 'subgraph-check-approver', namespaces: [ns.id] }),
      );

      expect(rbac.ruleFor('subgraph-admin')).toEqual({ namespaces: [], resources: [] });
      expect(rbac.ruleFor('subgraph-check-approver')).toEqual({ namespaces: [ns.id], resources: [] });
      expect(rbac.canManageOverrides(fakeTarget({ namespace: ns.id }))).toBe(true);
      expect(rbac.canManageOverrides(fakeTarget())).toBe(false);
    });

    test('Scoped rules of the same role from several groups are combined', () => {
      const ns = fakeNamespace();
      const subgraph = fakeTarget();
      const rbac = createTestRBACEvaluator(
        createTestGroup({ role: 'subgraph-admin', namespaces: [ns.id] }),
        createTestGroup({ role: 'subgraph-admin', resources: [subgraph.targetId] }),
      );

      expect(rbac.ruleFor('subgraph-admin')).toEqual({ namespaces: [ns.id], resources: [subgraph.targetId] });
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns.id }))).toBe(true);
      expect(rbac.canUpdateSubGraph(subgraph)).toBe(true);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
    });
  });

  test('Should be admin when using legacy API key', () => {
    const rbac = createAPIKeyTestRBACEvaluator();

    expect(rbac.isApiKey).toBe(true);
    expect(rbac.isOrganizationAdmin).toBe(true);
  });

  // Tests for every role

  describe('organization-admin', () => {
    test('Should have access to everything', () => {
      const rbac = createTestRBACEvaluator(orgAdmin);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(true);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(true);
      expect(rbac.isOrganizationApiKeyManager).toBe(true);
      expect(rbac.isOrganizationViewer).toBe(true);
      expect(rbac.canCreateNamespace).toBe(true);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(true);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(true);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(true);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(true);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(true);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(true);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(true);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(true);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(true);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(true);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(true);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(true);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(true);
    });
  });

  describe('organization-developer', () => {
    test('Should have access to every organization resource', () => {
      const rbac = createTestRBACEvaluator(orgDeveloper);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(true);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(true);
      expect(rbac.canCreateNamespace).toBe(true);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(true);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(true);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(true);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(true);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(true);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(true);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(true);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(true);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(true);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(true);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(true);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(true);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(true);
    });
  });

  describe('organization-apikey-manager', () => {
    test('Should only have access to API keys management', () => {
      const rbac = createTestRBACEvaluator(orgApiKeyManager);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(true);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(false);
    });
  });

  describe('organization-viewer', () => {
    test('Should have readonly access to organization', () => {
      const rbac = createTestRBACEvaluator(orgViewer);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(true);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(true);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(true);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(true);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(true);
    });
  });

  describe('namespace-admin', () => {
    test('Should have write access to every namespace', () => {
      const rbac = createTestRBACEvaluator(namespaceAdmin);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(true);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(true);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(true);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(false);
    });

    test('Should have write access to granted namespaces', () => {
      const ns1 = fakeNamespace();
      const ns2 = fakeNamespace();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'namespace-admin', namespaces: [ns1.id] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(ns1)).toBe(true);
      expect(rbac.hasNamespaceWriteAccess(ns2)).toBe(false);
      expect(rbac.hasNamespaceReadAccess(ns1)).toBe(true);
      expect(rbac.hasNamespaceReadAccess(ns2)).toBe(false);
      expect(rbac.canCreateContract(ns1)).toBe(false);
      expect(rbac.canCreateFeatureFlag(ns1)).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.canCreateFederatedGraph(ns1)).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canCreateSubGraph(ns1)).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
    });
  });

  describe('namespace-viewer', () => {
    test('Should have readonly access to every namespace', () => {
      const rbac = createTestRBACEvaluator(namespaceViewer);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(true);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(false);
    });

    test('Should have readonly access to granted namespaces', () => {
      const ns1 = fakeNamespace();
      const ns2 = fakeNamespace();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'namespace-viewer', namespaces: [ns1.id] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(ns1)).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(ns2)).toBe(false);
      expect(rbac.hasNamespaceReadAccess(ns1)).toBe(true);
      expect(rbac.hasNamespaceReadAccess(ns2)).toBe(false);
      expect(rbac.canCreateContract(ns1)).toBe(false);
      expect(rbac.canCreateFeatureFlag(ns1)).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.canCreateFederatedGraph(ns1)).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canCreateSubGraph(ns1)).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
    });
  });

  describe('graph-admin', () => {
    test('Should have write access to every graph', () => {
      const rbac = createTestRBACEvaluator(graphAdmin);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(true);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(true);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(true);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(true);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(true);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(false);
    });

    test('Should have write access to every graph granted namespace', () => {
      const ns1 = fakeNamespace();
      const ns2 = fakeNamespace();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'graph-admin', namespaces: [ns1.id] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(ns1)).toBe(false);
      expect(rbac.hasNamespaceReadAccess(ns1)).toBe(false);
      expect(rbac.canCreateContract(ns1)).toBe(true);
      expect(rbac.canCreateContract(ns2)).toBe(false);
      expect(rbac.canCreateFeatureFlag(ns1)).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.canCreateFederatedGraph(ns1)).toBe(true);
      expect(rbac.canCreateFederatedGraph(ns2)).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.canDeleteFederatedGraph(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.canCreateSubGraph(ns1)).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
    });

    test('Should have write access to granted graphs', () => {
      const ns = randomUUID();
      const graph1 = fakeTarget({ namespace: ns });
      const graph2 = fakeTarget();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'graph-admin', resources: [graph1.targetId] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns))).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canDeleteFederatedGraph(graph1)).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(graph1)).toBe(true);
      expect(rbac.hasFederatedGraphWriteAccess(graph2)).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(graph1)).toBe(true);
      expect(rbac.hasFederatedGraphReadAccess(graph2)).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns }))).toBe(false);
    });
  });

  describe('graph-viewer', () => {
    test('Should have readonly access to every graph', () => {
      const rbac = createTestRBACEvaluator(graphViewer);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(true);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(false);
    });

    test('Should have readonly access to every graph in granted namespace', () => {
      const ns1 = fakeNamespace();
      const ns2 = fakeNamespace();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'graph-viewer', namespaces: [ns1.id] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(ns1)).toBe(false);
      expect(rbac.hasNamespaceReadAccess(ns1)).toBe(false);
      expect(rbac.canCreateContract(ns1)).toBe(false);
      expect(rbac.canCreateFeatureFlag(ns1)).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.canCreateFederatedGraph(ns1)).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.canCreateSubGraph(ns1)).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
    });

    test('Should have readonly access to granted graphs', () => {
      const ns = randomUUID();
      const graph1 = fakeTarget({ namespace: ns });
      const graph2 = fakeTarget();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'graph-viewer', resources: [graph1.targetId] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns))).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(graph1)).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(graph1)).toBe(true);
      expect(rbac.hasFederatedGraphReadAccess(graph2)).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns }))).toBe(false);
    });
  });

  describe('canOverrideCheckChanges', () => {
    test('Graph writers can override the changes of any check, including checks of new subgraphs', () => {
      const graph = fakeTarget();

      for (const group of [
        orgAdmin,
        orgDeveloper,
        createTestGroup({ role: 'graph-admin', resources: [graph.targetId] }),
      ]) {
        const rbac = createTestRBACEvaluator(group);
        expect(rbac.canOverrideCheckChanges(graph, [fakeTarget(), null])).toBe(true);
        expect(rbac.canOverrideCheckChanges(graph, [])).toBe(true);
      }
    });

    test('Check approver with read access can override the changes of checks of its subgraphs', () => {
      const graph = fakeTarget();
      const subgraph1 = fakeTarget();
      const subgraph2 = fakeTarget();
      const rbac = createTestRBACEvaluator(graphViewer, approver(subgraph1, subgraph2));

      expect(rbac.canOverrideCheckChanges(graph, [subgraph1])).toBe(true);
      expect(rbac.canOverrideCheckChanges(graph, [subgraph1, subgraph2])).toBe(true);
    });

    test('Check approver cannot override the changes of a check when any checked subgraph is not granted or does not exist', () => {
      const graph = fakeTarget();
      const subgraph = fakeTarget();
      const rbac = createTestRBACEvaluator(graphViewer, approver(subgraph));

      expect(rbac.canOverrideCheckChanges(graph, [subgraph, fakeTarget()])).toBe(false);
      expect(rbac.canOverrideCheckChanges(graph, [fakeTarget()])).toBe(false);
      expect(rbac.canOverrideCheckChanges(graph, [subgraph, null])).toBe(false);
      expect(rbac.canOverrideCheckChanges(graph, [])).toBe(false);
    });

    test('Check approver needs read access to the federated graph', () => {
      const subgraph = fakeTarget();
      const rbac = createTestRBACEvaluator(approver(subgraph));

      expect(rbac.canOverrideCheckChanges(fakeTarget(), [subgraph])).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(false);
      expect(rbac.hasSubGraphReadAccess(subgraph)).toBe(false);
    });

    test('Check approver granted a namespace can override the changes of checks of the subgraphs in it', () => {
      const ns1 = fakeNamespace();
      const rbac = createTestRBACEvaluator(
        graphViewer,
        createTestGroup({ role: 'subgraph-check-approver', namespaces: [ns1.id] }),
      );

      expect(rbac.canOverrideCheckChanges(fakeTarget(), [fakeTarget({ namespace: ns1.id })])).toBe(true);
      expect(rbac.canOverrideCheckChanges(fakeTarget(), [fakeTarget({ namespace: ns1.id }), fakeTarget()])).toBe(false);
    });

    test('Check approver cannot override the changes of checks of subgraphs outside the IdP namespaces', () => {
      const ns1 = fakeNamespace();
      const graph = fakeTarget({ namespace: ns1.id });
      const rbac = new RBACEvaluator(
        [graphViewer, createTestGroup({ role: 'subgraph-check-approver' })],
        undefined,
        false,
        {
          kind: 'restricted',
          namespaceIds: new Set([ns1.id]),
        },
      );

      expect(rbac.canOverrideCheckChanges(graph, [fakeTarget({ namespace: ns1.id })])).toBe(true);
      expect(rbac.canOverrideCheckChanges(graph, [fakeTarget()])).toBe(false);
    });

    test('Other subgraph roles on every checked subgraph do not allow overriding the changes of the check', () => {
      const graph = fakeTarget();
      const subgraph = fakeTarget();

      for (const role of ['subgraph-admin', 'subgraph-publisher', 'subgraph-checker', 'subgraph-viewer']) {
        const rbac = createTestRBACEvaluator(graphViewer, createTestGroup({ role, resources: [subgraph.targetId] }));
        expect(rbac.canOverrideCheckChanges(graph, [subgraph])).toBe(false);
      }
    });

    test('Namespace and graph viewer roles do not allow overriding the changes of a check', () => {
      const subgraph = fakeTarget();

      for (const group of [orgViewer, namespaceAdmin, namespaceViewer, graphViewer]) {
        expect(createTestRBACEvaluator(group).canOverrideCheckChanges(fakeTarget(), [subgraph])).toBe(false);
      }
    });

    test('Check approver granted the namespace of the graph can override the changes of a check that includes a new subgraph', () => {
      const ns = fakeNamespace();
      const graph = fakeTarget({ namespace: ns.id });
      const rbac = createTestRBACEvaluator(graphViewer, namespaceApprover(ns.id));

      expect(rbac.canOverrideCheckChanges(graph, [fakeTarget({ namespace: ns.id }), null])).toBe(true);
      expect(rbac.canOverrideCheckChanges(graph, [null])).toBe(true);
    });

    test('Check approver granted every namespace can override the changes of a check that includes a new subgraph', () => {
      const graph = fakeTarget();
      const rbac = createTestRBACEvaluator(graphViewer, createTestGroup({ role: 'subgraph-check-approver' }));

      expect(rbac.canOverrideCheckChanges(graph, [fakeTarget({ namespace: graph.namespaceId }), null])).toBe(true);
    });

    test('Check approver granted another namespace cannot override the changes of a check that includes a new subgraph', () => {
      const graph = fakeTarget();
      const rbac = createTestRBACEvaluator(graphViewer, namespaceApprover(fakeNamespace().id));

      expect(rbac.canOverrideCheckChanges(graph, [null])).toBe(false);
    });

    test('Check approver granted the namespace of the graph without graph read access cannot override the changes of a check that includes a new subgraph', () => {
      const ns = fakeNamespace();
      const rbac = createTestRBACEvaluator(namespaceApprover(ns.id));

      expect(rbac.canOverrideCheckChanges(fakeTarget({ namespace: ns.id }), [null])).toBe(false);
    });

    test('Check approver granted every namespace cannot override the changes of a check that includes a new subgraph outside the IdP namespaces', () => {
      const allowedNs = fakeNamespace();
      const graph = fakeTarget();
      // The rule has no namespaces or subgraphs, so the role has access to every namespace.
      const rbac = new RBACEvaluator(
        [graphViewer, createTestGroup({ role: 'subgraph-check-approver' })],
        undefined,
        false,
        { kind: 'restricted', namespaceIds: new Set([allowedNs.id, graph.namespaceId]) },
      );
      const rbacOutsideIdp = new RBACEvaluator(
        [graphViewer, createTestGroup({ role: 'subgraph-check-approver' })],
        undefined,
        false,
        { kind: 'restricted', namespaceIds: new Set([allowedNs.id]) },
      );

      expect(rbac.canOverrideCheckChanges(graph, [null])).toBe(true);
      expect(rbacOutsideIdp.canOverrideCheckChanges(graph, [null])).toBe(false);
    });
  });

  describe('canManageOverrides', () => {
    test('Graph writers can manage the overrides of the graph', () => {
      const graph = fakeTarget();

      for (const group of [
        orgAdmin,
        orgDeveloper,
        createTestGroup({ role: 'graph-admin', resources: [graph.targetId] }),
      ]) {
        expect(createTestRBACEvaluator(group).canManageOverrides(graph)).toBe(true);
      }
    });

    test('Check approver granted the namespace of the graph with graph read access can manage the overrides of the graph', () => {
      const ns = fakeNamespace();
      const graph = fakeTarget({ namespace: ns.id });

      for (const readAccess of [
        graphViewer,
        orgViewer,
        createTestGroup({ role: 'graph-viewer', resources: [graph.targetId] }),
      ]) {
        expect(createTestRBACEvaluator(readAccess, namespaceApprover(ns.id)).canManageOverrides(graph)).toBe(true);
      }
    });

    test('Check approver granted every namespace with graph read access can manage the overrides of the graph', () => {
      const rbac = createTestRBACEvaluator(graphViewer, createTestGroup({ role: 'subgraph-check-approver' }));

      expect(rbac.canManageOverrides(fakeTarget())).toBe(true);
    });

    test('Check approver granted specific subgraphs cannot manage the overrides of the graph, even when they are every subgraph of the namespace', () => {
      const ns = fakeNamespace();
      const graph = fakeTarget({ namespace: ns.id });
      const rbac = createTestRBACEvaluator(
        graphViewer,
        approver(fakeTarget({ namespace: ns.id }), fakeTarget({ namespace: ns.id })),
      );

      expect(rbac.canManageOverrides(graph)).toBe(false);
    });

    test('Check approver granted another namespace cannot manage the overrides of the graph', () => {
      const rbac = createTestRBACEvaluator(graphViewer, namespaceApprover(fakeNamespace().id));

      expect(rbac.canManageOverrides(fakeTarget())).toBe(false);
    });

    test('Check approver granted the namespace of the graph without graph read access cannot manage the overrides of the graph', () => {
      const ns = fakeNamespace();
      const graph = fakeTarget({ namespace: ns.id });

      for (const readAccess of [
        createTestGroup({ role: 'graph-viewer', resources: [fakeTarget({ namespace: ns.id }).targetId] }),
        createTestGroup({ role: 'graph-viewer', namespaces: [fakeNamespace().id] }),
        namespaceViewer,
      ]) {
        expect(createTestRBACEvaluator(readAccess, namespaceApprover(ns.id)).canManageOverrides(graph)).toBe(false);
      }
      expect(createTestRBACEvaluator(namespaceApprover(ns.id)).canManageOverrides(graph)).toBe(false);
    });

    test('Check approver granted every namespace cannot manage the overrides of a graph outside the IdP namespaces', () => {
      const allowedNs = fakeNamespace();
      const rbac = new RBACEvaluator(
        [graphViewer, createTestGroup({ role: 'subgraph-check-approver' })],
        undefined,
        false,
        { kind: 'restricted', namespaceIds: new Set([allowedNs.id]) },
      );

      expect(rbac.canManageOverrides(fakeTarget({ namespace: allowedNs.id }))).toBe(true);
      expect(rbac.canManageOverrides(fakeTarget())).toBe(false);
    });

    test('Other subgraph roles granted the namespace of the graph do not allow managing the overrides of the graph', () => {
      const ns = fakeNamespace();
      const graph = fakeTarget({ namespace: ns.id });

      for (const role of ['subgraph-admin', 'subgraph-publisher', 'subgraph-checker', 'subgraph-viewer']) {
        const rbac = createTestRBACEvaluator(graphViewer, createTestGroup({ role, namespaces: [ns.id] }));
        expect(rbac.canManageOverrides(graph)).toBe(false);
      }
    });

    test('Viewer and namespace roles do not allow managing the overrides of the graph', () => {
      for (const group of [orgViewer, namespaceAdmin, namespaceViewer, graphViewer]) {
        expect(createTestRBACEvaluator(group).canManageOverrides(fakeTarget())).toBe(false);
      }
    });
  });

  describe('subgraph-admin', () => {
    test('Should have write access to every graph', () => {
      const rbac = createTestRBACEvaluator(subgraphAdmin);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(true);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(true);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(true);
    });

    test('Should have write access to every graph in granted namespace', () => {
      const ns1 = fakeNamespace();
      const ns2 = fakeNamespace();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'subgraph-admin', namespaces: [ns1.id] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(ns1)).toBe(false);
      expect(rbac.hasNamespaceReadAccess(ns1)).toBe(false);
      expect(rbac.canCreateContract(ns1)).toBe(false);
      expect(rbac.canCreateFeatureFlag(ns1)).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.canCreateFederatedGraph(ns1)).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canCreateSubGraph(ns1)).toBe(true);
      expect(rbac.canCreateSubGraph(ns2)).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
    });

    test('Should have write access to granted graphs', () => {
      const ns = randomUUID();
      const graph1 = fakeTarget({ namespace: ns });
      const graph2 = fakeTarget();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'subgraph-admin', resources: [graph1.targetId] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns))).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canUpdateSubGraph(graph1)).toBe(true);
      expect(rbac.canUpdateSubGraph(graph2)).toBe(false);
      expect(rbac.canDeleteSubGraph(graph1)).toBe(false);
      expect(rbac.canDeleteSubGraph(graph2)).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(graph1)).toBe(true);
      expect(rbac.hasSubGraphWriteAccess(graph2)).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(graph1)).toBe(true);
      expect(rbac.hasSubGraphCheckAccess(graph2)).toBe(false);
      expect(rbac.hasSubGraphReadAccess(graph1)).toBe(true);
      expect(rbac.hasSubGraphReadAccess(graph2)).toBe(false);
    });
  });

  describe('subgraph-publisher', () => {
    test('Should have publish access to every graph', () => {
      const rbac = createTestRBACEvaluator(subgraphPublisher);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(true);
    });

    test('Should have publish access to every graph in granted namespace', () => {
      const ns1 = fakeNamespace();
      const ns2 = fakeNamespace();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'subgraph-publisher', namespaces: [ns1.id] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(ns1)).toBe(false);
      expect(rbac.hasNamespaceReadAccess(ns1)).toBe(false);
      expect(rbac.canCreateContract(ns1)).toBe(false);
      expect(rbac.canCreateFeatureFlag(ns1)).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.canCreateFederatedGraph(ns1)).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canCreateSubGraph(ns1)).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
    });

    test('Should have publish access to granted graphs', () => {
      const ns = randomUUID();
      const graph1 = fakeTarget({ namespace: ns });
      const graph2 = fakeTarget();
      const rbac = createTestRBACEvaluator(
        createTestGroup({ role: 'subgraph-publisher', resources: [graph1.targetId] }),
      );

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns))).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canUpdateSubGraph(graph1)).toBe(false);
      expect(rbac.canDeleteSubGraph(graph1)).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(graph1)).toBe(true);
      expect(rbac.hasSubGraphWriteAccess(graph2)).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(graph1)).toBe(true);
      expect(rbac.hasSubGraphCheckAccess(graph2)).toBe(false);
      expect(rbac.hasSubGraphReadAccess(graph1)).toBe(true);
      expect(rbac.hasSubGraphReadAccess(graph2)).toBe(false);
    });
  });

  describe('subgraph-checker', () => {
    test('Should have check access to every graph', () => {
      const rbac = createTestRBACEvaluator(subgraphChecker);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(true);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(true);
    });

    test('Should have check access to every graph in granted namespace', () => {
      const ns1 = fakeNamespace();
      const ns2 = fakeNamespace();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'subgraph-checker', namespaces: [ns1.id] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(ns1)).toBe(false);
      expect(rbac.hasNamespaceReadAccess(ns1)).toBe(false);
      expect(rbac.canCreateContract(ns1)).toBe(false);
      expect(rbac.canCreateFeatureFlag(ns1)).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.canCreateFederatedGraph(ns1)).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canCreateSubGraph(ns1)).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
    });

    test('Should have check access to granted graphs', () => {
      const ns = randomUUID();
      const graph1 = fakeTarget({ namespace: ns });
      const graph2 = fakeTarget();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'subgraph-checker', resources: [graph1.targetId] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns))).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canUpdateSubGraph(graph1)).toBe(false);
      expect(rbac.canDeleteSubGraph(graph1)).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(graph1)).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(graph1)).toBe(true);
      expect(rbac.hasSubGraphCheckAccess(graph2)).toBe(false);
      expect(rbac.hasSubGraphReadAccess(graph1)).toBe(true);
      expect(rbac.hasSubGraphReadAccess(graph2)).toBe(false);
    });
  });

  describe('subgraph-viewer', () => {
    test('Should have readonly access to every graph', () => {
      const rbac = createTestRBACEvaluator(subgraphViewer);

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace())).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace())).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace())).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace())).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag())).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace())).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget())).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace())).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget())).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget())).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget())).toBe(true);
    });

    test('Should have readonly access to every graph in granted namespace', () => {
      const ns1 = fakeNamespace();
      const ns2 = fakeNamespace();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'subgraph-viewer', namespaces: [ns1.id] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(ns1)).toBe(false);
      expect(rbac.hasNamespaceReadAccess(ns1)).toBe(false);
      expect(rbac.canCreateContract(ns1)).toBe(false);
      expect(rbac.canCreateFeatureFlag(ns1)).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.hasFeatureFlagReadAccess(fakeFeatureFlag(ns1.id))).toBe(false);
      expect(rbac.canCreateFederatedGraph(ns1)).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canCreateSubGraph(ns1)).toBe(false);
      expect(rbac.canUpdateSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.canDeleteSubGraph(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(fakeTarget({ namespace: ns1.id }))).toBe(false);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns1.id }))).toBe(true);
      expect(rbac.hasSubGraphReadAccess(fakeTarget({ namespace: ns2.id }))).toBe(false);
    });

    test('Should have readonly access to granted graphs', () => {
      const ns = randomUUID();
      const graph1 = fakeTarget({ namespace: ns });
      const graph2 = fakeTarget();
      const rbac = createTestRBACEvaluator(createTestGroup({ role: 'subgraph-viewer', resources: [graph1.targetId] }));

      expect(rbac.groups).toHaveLength(1);
      expect(rbac.isOrganizationAdmin).toBe(false);
      expect(rbac.isOrganizationAdminOrDeveloper).toBe(false);
      expect(rbac.isOrganizationApiKeyManager).toBe(false);
      expect(rbac.isOrganizationViewer).toBe(false);
      expect(rbac.canCreateNamespace).toBe(false);
      expect(rbac.hasNamespaceWriteAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasNamespaceReadAccess(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateContract(fakeNamespace(ns))).toBe(false);
      expect(rbac.canCreateFeatureFlag(fakeNamespace(ns))).toBe(false);
      expect(rbac.hasFeatureFlagWriteAccess(fakeFeatureFlag(ns))).toBe(false);
      expect(rbac.canCreateFederatedGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canDeleteFederatedGraph(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphWriteAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.hasFederatedGraphReadAccess(fakeTarget({ namespace: ns }))).toBe(false);
      expect(rbac.canCreateSubGraph(fakeNamespace(ns))).toBe(false);
      expect(rbac.canUpdateSubGraph(graph1)).toBe(false);
      expect(rbac.canDeleteSubGraph(graph1)).toBe(false);
      expect(rbac.hasSubGraphWriteAccess(graph1)).toBe(false);
      expect(rbac.hasSubGraphCheckAccess(graph1)).toBe(false);
      expect(rbac.hasSubGraphReadAccess(graph1)).toBe(true);
      expect(rbac.hasSubGraphReadAccess(graph2)).toBe(false);
    });
  });
});

function fakeNamespace(id?: string) {
  return { id: id ?? randomUUID() };
}

function fakeFeatureFlag(namespace?: string) {
  return { namespaceId: namespace ?? randomUUID() };
}

function approver(...subgraphs: { targetId: string }[]) {
  return createTestGroup({ role: 'subgraph-check-approver', resources: subgraphs.map((s) => s.targetId) });
}

function namespaceApprover(namespaceId: string) {
  return createTestGroup({ role: 'subgraph-check-approver', namespaces: [namespaceId] });
}

function fakeTarget(input?: { id?: string; namespace?: string; userId?: string }) {
  return {
    targetId: input?.id ?? randomUUID(),
    namespaceId: input?.namespace ?? randomUUID(),
    creatorUserId: input?.userId,
  };
}
