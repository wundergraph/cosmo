import { ExclamationTriangleIcon } from '@heroicons/react/24/outline';
import { useQuery } from '@connectrpc/connect-query';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { getGraphMetricsHealth } from '@wundergraph/cosmo-connect/dist/platform/v1/platform-PlatformService_connectquery';
import { docsBaseURL } from '@/lib/constants';
import { cn } from '@/lib/utils';

const metricTemporalityDocsURL =
  docsBaseURL + '/router/open-telemetry/setup-opentelemetry-collector#metric-temporality';

export const CumulativeMetricsBanner = ({
  federatedGraphName,
  namespace,
  className,
}: {
  federatedGraphName: string;
  namespace: string;
  className?: string;
}) => {
  const { data } = useQuery(getGraphMetricsHealth, { federatedGraphName, namespace });

  if (data?.response?.code !== EnumStatusCode.OK || !data.sendsCumulativeMetrics) {
    return null;
  }

  return (
    <div
      className={cn(
        'flex items-center space-x-2.5 border-b border-amber-500/40 bg-amber-500/10 px-4 py-2 text-amber-700 dark:text-amber-400 lg:px-6 xl:px-8',
        className,
      )}
    >
      <ExclamationTriangleIcon className="h-5 w-5 shrink-0" />
      <div className="text-xs">
        Your routers are sending cumulative metrics, so request counts and latency for this graph are wrong. Export
        delta metrics, or send them straight to Cosmo Cloud.{' '}
        <a href={metricTemporalityDocsURL} target="_blank" rel="noreferrer" className="font-medium underline">
          Learn more
        </a>
      </div>
    </div>
  );
};
