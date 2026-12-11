import { GraphiQLPlugin } from '@graphiql/react';
import { SyntheticEvent } from 'react';
import { FaMagic } from 'react-icons/fa';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { TERMS_NOT_ACCEPTED_MESSAGE } from '@/components/settings/ai/cosmo-ai-terms-of-service';

const LockedPromptToQueryIcon = () => {
  const stopPropagation = (e: SyntheticEvent) => e.stopPropagation();

  return (
    <span
      className="prompt-to-query-locked"
      onClick={stopPropagation}
      onPointerDown={stopPropagation}
      onPointerMove={stopPropagation}
    >
      <Tooltip>
        <TooltipTrigger asChild>
          <span className="flex h-full w-full items-center justify-center opacity-40">
            <FaMagic aria-hidden="true" />
          </span>
        </TooltipTrigger>
        <TooltipContent side="right">{TERMS_NOT_ACCEPTED_MESSAGE}</TooltipContent>
      </Tooltip>
    </span>
  );
};

const LockedPromptToQueryPanel = () => (
  <div className="flex flex-col gap-y-2">
    <div className="graphiql-doc-explorer-title">Prompt to Query</div>
    <p className="text-sm text-muted-foreground">{TERMS_NOT_ACCEPTED_MESSAGE}</p>
  </div>
);

/**
 * Takes the place of `promptToQueryPlugin` while the organization has the feature enabled but an
 * administrator has yet to accept its terms.
 */
export const lockedPromptToQueryPlugin: GraphiQLPlugin = {
  title: 'Prompt to Query',
  icon: LockedPromptToQueryIcon,
  content: LockedPromptToQueryPanel,
};
