// @vitest-environment jsdom
import { describe, expect, it } from 'vitest';
import { syncResolvedTheme } from '../src/lib/use-resolved-theme';

describe('syncResolvedTheme', () => {
  it('uses light styling for the default light system theme', () => {
    const body = document.createElement('body');
    const root = document.createElement('html');
    root.classList.add('!dark');

    expect(syncResolvedTheme(body, root, false)).toBe('light');
    expect(root.classList.contains('!dark')).toBe(false);
  });

  it('respects an explicit light theme over the dark system preference', () => {
    const body = document.createElement('body');
    const root = document.createElement('html');
    body.classList.add('graphiql-light');
    root.classList.add('!dark');

    expect(syncResolvedTheme(body, root, true)).toBe('light');
    expect(root.classList.contains('!dark')).toBe(false);
  });

  it('applies dark styling for an explicit or system dark theme', () => {
    const body = document.createElement('body');
    const root = document.createElement('html');

    expect(syncResolvedTheme(body, root, true)).toBe('dark');
    expect(root.classList.contains('!dark')).toBe(true);

    body.classList.add('graphiql-dark');
    expect(syncResolvedTheme(body, root, false)).toBe('dark');
    expect(root.classList.contains('!dark')).toBe(true);
  });

  it('updates dark styling when the GraphiQL theme changes', () => {
    const body = document.createElement('body');
    const root = document.createElement('html');
    body.classList.add('graphiql-light');

    expect(syncResolvedTheme(body, root, true)).toBe('light');
    expect(root.classList.contains('!dark')).toBe(false);

    body.classList.replace('graphiql-light', 'graphiql-dark');
    expect(syncResolvedTheme(body, root, false)).toBe('dark');
    expect(root.classList.contains('!dark')).toBe(true);
  });
});
