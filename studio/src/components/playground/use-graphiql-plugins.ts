import type { GraphiQLPlugin } from '@graphiql/react';
import { useEffect, useState } from 'react';

const openPluginButton = (): HTMLButtonElement | null =>
  document.querySelector<HTMLButtonElement>('.graphiql-sidebar button.active[aria-label^="Hide "]');

export const useGraphiQLPlugins = (offeredPlugins: GraphiQLPlugin[]): GraphiQLPlugin[] => {
  const [plugins, setPlugins] = useState(offeredPlugins);

  useEffect(() => {
    if (offeredPlugins === plugins) {
      return;
    }

    const button = openPluginButton();
    const openTitle = button?.getAttribute('aria-label')?.slice(5);
    const openPlugin = plugins.find((plugin) => plugin.title === openTitle);
    if (button && openPlugin && !offeredPlugins.includes(openPlugin)) {
      // Runs GraphiQL's click handler synchronously; its state updates render together with the new list.
      button.click();
    }

    setPlugins(offeredPlugins);
  }, [offeredPlugins, plugins]);

  return plugins;
};
