import { useMutation } from '@connectrpc/connect-query';
import { GraphiQLPlugin, useEditorContext } from '@graphiql/react';
import { ExclamationTriangleIcon } from '@radix-ui/react-icons';
import { generateQuery } from '@wundergraph/cosmo-connect/dist/ai/v1/ai-AIService_connectquery';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { useContext, useEffect, useReducer, useRef, useState } from 'react';
import { FaMagic } from 'react-icons/fa';
import { PlaygroundContext } from '@/components/playground/types';
import { Button } from '@/components/ui/button';
import { Textarea } from '@/components/ui/textarea';

/**
 * Builds a variables document with one `null` entry for each variable in the JSON schema,
 * so the user sees which variables the generated operation needs.
 */
export const variablesTemplate = (variablesSchema: string): string => {
  try {
    const keys = Object.keys(JSON.parse(variablesSchema).properties ?? {});
    return keys.length ? JSON.stringify(Object.fromEntries(keys.map((key) => [key, null])), null, 2) : '';
  } catch {
    return '';
  }
};

type PendingOpen = { query: string; variables: string; tabIdsBefore: string[] };

type GenerationState = { description: string; error: string; pendingOpen: PendingOpen | null };

type GenerationAction =
  | { type: 'PROMPT_SUBMITTED' }
  | { type: 'QUERY_GENERATED'; description: string; pendingOpen: PendingOpen }
  | { type: 'GENERATION_FAILED'; error: string }
  | { type: 'QUERY_OPENED' };

const generationReducer = (state: GenerationState, action: GenerationAction): GenerationState => {
  switch (action.type) {
    case 'PROMPT_SUBMITTED':
      return { ...state, description: '', error: '' };
    case 'QUERY_GENERATED':
      return { description: action.description, error: '', pendingOpen: action.pendingOpen };
    case 'GENERATION_FAILED':
      return { ...state, description: '', error: action.error };
    case 'QUERY_OPENED':
      return { ...state, pendingOpen: null };
  }
};

export const PromptToQueryPanel = () => {
  const { schemaVersionId, graphId: federatedGraphId } = useContext(PlaygroundContext);
  const { tabs, activeTabIndex, addTab, changeTab, queryEditor, variableEditor, updateActiveTabValues } =
    useEditorContext({ nonNull: true });

  const latestTabs = useRef(tabs);
  latestTabs.current = tabs;

  const [prompt, setPrompt] = useState('');
  const [{ description, error, pendingOpen }, dispatch] = useReducer(generationReducer, {
    description: '',
    error: '',
    pendingOpen: null,
  });

  const { mutate, isPending } = useMutation(generateQuery);

  const canSubmit = !!prompt.trim() && !!schemaVersionId && !!federatedGraphId;

  const submit = () => {
    if (!canSubmit || isPending) {
      return;
    }

    dispatch({ type: 'PROMPT_SUBMITTED' });
    mutate(
      {
        version: schemaVersionId,
        prompt: prompt.trim(),
        federatedGraphId,
      },
      {
        onSuccess({ response, query }) {
          if (response?.code !== EnumStatusCode.OK || !query?.document) {
            dispatch({
              type: 'GENERATION_FAILED',
              error: response?.details || 'Could not generate a query from this prompt.',
            });
            return;
          }

          // GraphiQL cannot create a tab with contents, so ask for an empty tab
          // and fill it in the effect below after it renders.
          dispatch({
            type: 'QUERY_GENERATED',
            description: query.description,
            pendingOpen: {
              query: query.document,
              variables: variablesTemplate(query.variablesSchema),
              tabIdsBefore: latestTabs.current.map((tab) => tab.id),
            },
          });
          addTab();
        },
        onError() {
          dispatch({ type: 'GENERATION_FAILED', error: 'Could not generate a query from this prompt.' });
        },
      },
    );
  };

  useEffect(() => {
    if (!pendingOpen || !queryEditor || !variableEditor) {
      return;
    }

    const targetIndex = tabs.findIndex((tab) => !pendingOpen.tabIdsBefore.includes(tab.id));
    // The new tab has not rendered yet. This effect runs again when it does.
    if (targetIndex === -1) {
      return;
    }

    // `updateActiveTabValues` writes to the active tab only.
    if (targetIndex !== activeTabIndex) {
      changeTab(targetIndex);
      return;
    }

    // Record first: GraphiQL restores the stored values of a tab on every sync.
    updateActiveTabValues({ query: pendingOpen.query, variables: pendingOpen.variables });
    queryEditor.setValue(pendingOpen.query);
    variableEditor.setValue(pendingOpen.variables);
    dispatch({ type: 'QUERY_OPENED' });
  }, [pendingOpen, tabs, activeTabIndex, changeTab, queryEditor, variableEditor, updateActiveTabValues]);

  return (
    <div className="flex h-full flex-col gap-y-3">
      <span className="graph-collections-header truncate">Prompt to Query</span>
      <p className="text-xs text-muted-foreground">
        Describe the data that you need. The generated operation opens in a new tab.
      </p>
      <Textarea
        value={prompt}
        onChange={(event) => setPrompt(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) {
            event.preventDefault();
            submit();
          }
        }}
        rows={5}
        placeholder="Show the ten most recent orders with the customer name"
        aria-label="Prompt"
        disabled={isPending}
      />
      <Button size="sm" onClick={submit} disabled={!canSubmit} isLoading={isPending}>
        Generate query
      </Button>

      {error && (
        <div
          role="alert"
          className="flex items-start gap-x-2 rounded border border-dashed p-2 text-xs text-muted-foreground"
        >
          <ExclamationTriangleIcon className="mt-0.5 h-3 w-3 shrink-0" />
          <span className="whitespace-pre-wrap">{error}</span>
        </div>
      )}

      {description && <p className="whitespace-pre-wrap text-xs text-muted-foreground">{description}</p>}
    </div>
  );
};

/**
 * Defined once at module scope. GraphiQL registers the plugin again when the
 * object identity changes.
 */
export const promptToQueryPlugin: GraphiQLPlugin = {
  title: 'Prompt to Query',
  icon: function PromptToQueryIcon() {
    return <FaMagic />;
  },
  content: PromptToQueryPanel,
};
