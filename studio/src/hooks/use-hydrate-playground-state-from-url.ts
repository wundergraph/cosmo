import { PlaygroundContext, PlaygroundUrlState, TabsState, TabState } from '@/components/playground/types';
import { useToast } from '@/components/ui/use-toast';
import { PLAYGROUND_STATE_QUERY_PARAM } from '@/lib/constants';
import { extractStateFromUrl } from '@/lib/playground-url-state-decoding';
import { useRouter } from 'next/router';
import { useContext, useEffect, useRef, useState } from 'react';

export const useHydratePlaygroundStateFromUrl = (
  tabsState: TabsState,
  setQuery: (query: string) => void,
  setVariables: (variables: string) => void,
  setHeaders: (headers: string) => void,
  setTabsState: (state: TabsState) => void,
  isGraphiqlRendered: boolean,
) => {
  const router = useRouter();
  const { isReady, pathname, query: routerQuery, replace } = router;
  const { toast } = useToast();
  const toastRef = useRef<typeof toast>(toast);

  // `setIsHydrated` is used to avoid race conditions.
  // First hydration should be done from the URL, and
  // then only childrens of Playground should be able to update state.
  const { setIsHydrated } = useContext(PlaygroundContext);

  const [pendingHydrationState, setPendingHydrationState] = useState<PlaygroundUrlState | null>(null);
  // The playground page can be reused for multiple shared links, so only skip the exact URL state already processed.
  const processedUrlStateKey = useRef<string | null>(null);

  // On mount: extract and clear URL state
  useEffect(() => {
    if (!isReady) {
      return;
    }

    const { [PLAYGROUND_STATE_QUERY_PARAM]: playgroundUrlState, ...query } = routerQuery;

    if (!playgroundUrlState || typeof playgroundUrlState !== 'string') {
      setIsHydrated(true);
      return;
    }

    const urlStateKey = `${pathname}:${playgroundUrlState}`;
    if (processedUrlStateKey.current === urlStateKey) {
      return;
    }

    processedUrlStateKey.current = urlStateKey;

    try {
      const state = extractStateFromUrl();
      if (!state) {
        setIsHydrated(true);
        return;
      }

      setPendingHydrationState(state);

      // Clear the URL param immediately
      replace({ pathname, query }, undefined, {
        shallow: true,
      });
    } catch (err) {
      if (process.env.NODE_ENV === 'development') {
        console.error('[Playground] Error extracting state from URL:', (err as Error)?.message);
      }
      // We avoid effect run by storing toast in ref. There's low chance of hitting the error and at that
      // point it wouldn't matter that much anyway.
      toastRef.current({
        title: 'Unable to Load Shared Playground State',
        description: 'The shared URL may be incorrect. Please double-check and try again.',
        variant: 'destructive',
      });
      setIsHydrated(true);
    }
  }, [isReady, pathname, replace, routerQuery, setIsHydrated]);

  const addNewTabForHydration = (state: PlaygroundUrlState) => {
    // Create a new tab with the shared state
    const newTabId = crypto.randomUUID();
    const newTab: TabState = {
      id: newTabId,
      title: '', // GraphiQL will set this automatically
      query: state.operation,
      variables: state.variables || '',
      headers: state.headers || '',
      hash: '',
      operationName: '', // GraphiQL will set this automatically
      response: null,
    };

    // Add the new tab and make it active
    const newTabs = [...tabsState.tabs, newTab];
    setTabsState({
      activeTabIndex: newTabs.length - 1,
      tabs: newTabs,
    });

    return newTabId;
  };

  useEffect(() => {
    // We have an early bailout condition to avoid race condition with GraphiQL.
    // Let GraphiQL first render and complete its logic related to `onTabChange`.
    // Once that's completed, we can hydrate the state from URL
    // For hydration, we avoid making changes into the active tab index.
    // We instead created a new tab and updated the PlaygroundContext.tabsState
    if (!isGraphiqlRendered || tabsState.tabs.length === 0 || !pendingHydrationState) {
      return;
    }

    const newTabId = addNewTabForHydration(pendingHydrationState);
    if (process.env.NODE_ENV === 'development') {
      console.info('[Playground] New tab added for hydration: ', newTabId);
    }

    // Set the state for the new tab
    setQuery(pendingHydrationState.operation);
    if (pendingHydrationState.variables) {
      setVariables(pendingHydrationState.variables);
    }

    if (pendingHydrationState.headers) {
      setHeaders(pendingHydrationState.headers);
    }

    setIsHydrated(true);
    setPendingHydrationState(null);

    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pendingHydrationState, isGraphiqlRendered, tabsState.tabs.length]);
};
