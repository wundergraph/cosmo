import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import NewFeaturesPopup from '@/components/dashboard/NewFeaturesPopup';

beforeEach(() => window.localStorage.clear());

afterEach(() => {
  cleanup();
  vi.unstubAllEnvs();
});

test('The card "Discover Hub" leads to Hub when the menu has no link to it', () => {
  vi.stubEnv('NEXT_PUBLIC_HUB_URL', 'APP_NEXT_HUB_URL');

  render(<NewFeaturesPopup />);

  expect(screen.getByText('Explore Hub').closest('a')?.getAttribute('href')).toBe(
    'https://hub.wundergraph.com/login?utm_source=cosmo&utm_content=popup&utm_medium=internal',
  );
});

test('The card "Discover Hub" is not shown when the menu links to Hub', () => {
  vi.stubEnv('NEXT_PUBLIC_HUB_URL', 'https://hub.example.com');

  render(<NewFeaturesPopup />);

  expect(screen.queryByText('Explore Hub')).toBeNull();
});
