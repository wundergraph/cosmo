export type SupportedRouterCompatibilityVersion = '1';

export const ROUTER_COMPATIBILITY_VERSION_ONE: Readonly<SupportedRouterCompatibilityVersion> = '1';

// The first router that executes a context binding. It joins ROUTER_COMPATIBILITY_VERSIONS with that router release.
export const ROUTER_COMPATIBILITY_VERSION_TWO = '2';

export const ROUTER_COMPATIBILITY_VERSIONS: ReadonlySet<SupportedRouterCompatibilityVersion> = new Set<
  Readonly<SupportedRouterCompatibilityVersion>
>([ROUTER_COMPATIBILITY_VERSION_ONE]);

export const LATEST_ROUTER_COMPATIBILITY_VERSION: Readonly<SupportedRouterCompatibilityVersion> = '1';

// isRouterCompatibilityVersionAtLeast reports whether a supported target version includes the capabilities of the
// required version. An unknown target supports nothing beyond the capabilities of every version.
export function isRouterCompatibilityVersionAtLeast(version: string, required: string): boolean {
  return (
    ROUTER_COMPATIBILITY_VERSIONS.has(version as SupportedRouterCompatibilityVersion) &&
    Number(version) >= Number(required)
  );
}
