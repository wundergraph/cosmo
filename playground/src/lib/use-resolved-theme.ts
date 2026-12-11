import { useEffect, useState } from 'react';

export const syncResolvedTheme = (body: HTMLElement, root: HTMLElement, prefersDark: boolean) => {
  let theme: 'light' | 'dark';
  if (body.classList.contains('graphiql-dark')) {
    theme = 'dark';
  } else if (body.classList.contains('graphiql-light')) {
    theme = 'light';
  } else {
    theme = prefersDark ? 'dark' : 'light';
  }

  root.classList.toggle('!dark', theme === 'dark');
  return theme;
};

export const useResolvedTheme = (forcedTheme?: string) => {
  const [theme, setTheme] = useState<'light' | 'dark'>();

  useEffect(() => {
    const updateTheme = () => {
      setTheme(
        syncResolvedTheme(
          document.body,
          document.documentElement,
          window.matchMedia('(prefers-color-scheme: dark)').matches,
        ),
      );
    };

    updateTheme();
    const observer = new MutationObserver(updateTheme);
    observer.observe(document.body, { attributes: true, attributeFilter: ['class'] });

    return () => observer.disconnect();
  }, []);

  return forcedTheme || theme;
};
