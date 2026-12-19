import { useCallback, useEffect, useReducer } from 'react';

export type RequestedPluginState = {
  requestedPlugin: string | undefined;
  collectionLinkOpened: boolean;
};

export type RequestedPluginAction = { type: 'COLLECTION_LINK_FOUND' } | { type: 'PANEL_CHANGED' };

export const initialRequestedPluginState: RequestedPluginState = {
  requestedPlugin: undefined,
  collectionLinkOpened: false,
};

export function requestedPluginReducer(
  state: RequestedPluginState,
  action: RequestedPluginAction,
): RequestedPluginState {
  switch (action.type) {
    case 'COLLECTION_LINK_FOUND':
      return state.collectionLinkOpened ? state : { requestedPlugin: 'Collections', collectionLinkOpened: true };
    case 'PANEL_CHANGED':
      return state.requestedPlugin === undefined ? state : { ...state, requestedPlugin: undefined };
  }
}

export const useRequestedPlugin = (hasCollectionLink: boolean) => {
  const [{ requestedPlugin }, dispatch] = useReducer(requestedPluginReducer, initialRequestedPluginState);

  useEffect(() => {
    if (hasCollectionLink) {
      dispatch({ type: 'COLLECTION_LINK_FOUND' });
    }
  }, [hasCollectionLink]);

  const onPanelChange = useCallback(() => dispatch({ type: 'PANEL_CHANGED' }), []);

  return { requestedPlugin, onPanelChange };
};
