import { createLocalStorage, type Storage as GraphiQLStorage } from '@graphiql/toolkit';

export class CosmoGraphiqlStorage implements GraphiQLStorage {
  constructor(graphId: string) {
    this.storage = createLocalStorage({ namespace: `cosmo-playground:${graphId}` });
  }

  private storage: GraphiQLStorage;

  public setItem = (key: string, value: string) => this.storage.setItem(key, value);
  public getItem = (key: string) => {
    // GraphiQL reads its saved theme before its forcedTheme effect runs. Start
    // with the theme next-themes has already applied to the document.
    if (key === 'graphiql:theme' && typeof document !== 'undefined') {
      return document.documentElement.classList.contains('dark') ? 'dark' : 'light';
    }

    // GraphiQL matches restored tabs by query, variables, and headers. When it restores headers from a
    // separate empty key, it adds a duplicate tab instead of selecting the matching persisted tab.
    if (key === 'graphiql:headers') {
      const tabState = this.storage.getItem('graphiql:tabState');

      if (tabState) {
        try {
          const parsed = JSON.parse(tabState);
          const activeTab = parsed?.tabs?.[parsed.activeTabIndex];

          if (activeTab && 'headers' in activeTab) {
            return activeTab.headers;
          }
        } catch {
          // Fall back to stored headers.
        }
      }
    }

    return this.storage.getItem(key);
  };
  public removeItem = (key: string) => this.storage.removeItem(key);
  public clear = () => this.storage.clear();
  public get length() {
    return this.storage.length;
  }
}
