// @vitest-environment jsdom
import { afterEach, describe, expect, it } from 'vitest';
import { CosmoGraphiqlStorage } from './graphiql-storage';

afterEach(() => {
  document.documentElement.classList.remove('light', 'dark');
  localStorage.clear();
});

describe('GraphiQL theme on startup', () => {
  it.each([
    ['light', 'dark'],
    ['dark', 'light'],
  ])('uses Studio’s %s theme after reload rather than the saved %s theme', (studioTheme, savedTheme) => {
    document.documentElement.classList.add(studioTheme);
    new CosmoGraphiqlStorage('graph').setItem('graphiql:theme', savedTheme);

    expect(new CosmoGraphiqlStorage('graph').getItem('graphiql:theme')).toBe(studioTheme);
  });
});
