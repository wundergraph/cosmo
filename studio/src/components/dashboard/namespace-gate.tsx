import { ExclamationTriangleIcon } from '@heroicons/react/24/outline';
import { NamespaceGateEmptyState } from '@/components/dashboard/namespace-gate-empty-state';
import { EmptyState } from '@/components/empty-state';
import { Button } from '@/components/ui/button';
import { useWorkspace } from '@/hooks/use-workspace';

export const NamespaceGate = ({ children }: React.PropsWithChildren) => {
  const { isLoading, hasFailed, namespaceByName, retry } = useWorkspace();

  if (hasFailed) {
    return (
      <EmptyState
        icon={<ExclamationTriangleIcon />}
        title="Could not load the namespaces"
        description="Cosmo did not answer. Please try again."
        actions={<Button onClick={() => retry()}>Retry</Button>}
      />
    );
  }

  if (!isLoading && namespaceByName.size === 0) {
    return <NamespaceGateEmptyState />;
  }

  return <>{children}</>;
};
