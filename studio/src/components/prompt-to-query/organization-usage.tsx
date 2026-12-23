import { Badge } from '@/components/ui/badge';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { formatResetWindow } from '@/lib/prompt-to-query-allotments';
import { PromptToQueryAllotment } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { AllotmentReset } from './allotment-reset';
import { AllotmentUsage } from './allotment-usage';

export const OrganizationUsage = ({ allotment }: { allotment?: PromptToQueryAllotment }) => (
  <Card>
    <CardHeader>
      <CardTitle>Organization limit</CardTitle>
      <CardDescription>
        {allotment
          ? `Shared by the members without an allotment and by router requests. Resets every ${formatResetWindow(allotment.resetWindowSeconds)}.`
          : 'Applies to the members without an allotment and to router requests.'}
      </CardDescription>
    </CardHeader>
    <CardContent className="flex flex-wrap items-end justify-between gap-4 text-sm">
      {allotment ? (
        <>
          <AllotmentUsage label="Organization usage" allotment={allotment} className="w-full max-w-sm" />
          <AllotmentReset allotment={allotment} />
        </>
      ) : (
        <Badge variant="outline">Unlimited</Badge>
      )}
    </CardContent>
  </Card>
);
