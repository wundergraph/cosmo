export type SupportedRouterCompatibilityVersion = '1' | '2';

export const ROUTER_COMPATIBILITY_VERSION_ONE: Readonly<SupportedRouterCompatibilityVersion> = '1';

// Version 2 executes one direct scalar context binding.
export const ROUTER_COMPATIBILITY_VERSION_TWO: Readonly<SupportedRouterCompatibilityVersion> = '2';

// Later versions join ROUTER_COMPATIBILITY_VERSIONS with the router releases that execute their context shapes.
// Version 3 adds the Apollo Federation selection shapes, and version 4 adds input object projections.
export const ROUTER_COMPATIBILITY_VERSION_THREE = '3';
export const ROUTER_COMPATIBILITY_VERSION_FOUR = '4';

export const ROUTER_COMPATIBILITY_VERSIONS: ReadonlySet<SupportedRouterCompatibilityVersion> = new Set<
  Readonly<SupportedRouterCompatibilityVersion>
>([ROUTER_COMPATIBILITY_VERSION_ONE, ROUTER_COMPATIBILITY_VERSION_TWO]);

// A graph without context bindings keeps version 1, so that older routers can serve it.
export const LATEST_ROUTER_COMPATIBILITY_VERSION: Readonly<SupportedRouterCompatibilityVersion> = '1';

// isRouterCompatibilityVersionAtLeast reports whether a supported target version includes the capabilities of the
// required version. An unknown target supports nothing beyond the capabilities of every version.
export function isRouterCompatibilityVersionAtLeast(version: string, required: string): boolean {
  return (
    ROUTER_COMPATIBILITY_VERSIONS.has(version as SupportedRouterCompatibilityVersion) &&
    Number(version) >= Number(required)
  );
}
