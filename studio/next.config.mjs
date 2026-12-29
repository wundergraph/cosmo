import withMarkdoc from '@markdoc/next.js';
import { withSentryConfig } from '@sentry/nextjs';
import pkg from './package.json' with { type: 'json' };

const isPreview = process.env.VERCEL_ENV === 'preview';
const isProduction = process.env.NODE_ENV === 'production';
// Allow it only for development once https://github.com/vercel/next.js/issues/23587 is fixed
const allowUnsafeEval = true;
// Report CSP violations to the console instead of blocking them
const debugCSP = false;
// Enable or disable the sentry integration
const isSentryEnabled = process.env.NEXT_PUBLIC_SENTRY_ENABLED === 'true';
const isSentryFeatureReplayEnabled = isSentryEnabled && process.env.NEXT_PUBLIC_SENTRY_REPLAY_ENABLED === 'true';
const clientTracesSampleRate = parseFloat(process.env.NEXT_PUBLIC_SENTRY_CLIENT_TRACES_SAMPLE_RATE || '0');
const serverSampleRate = parseFloat(process.env.SENTRY_SERVER_SAMPLE_RATE || '0');
const isHubSpotEnabled = !!process.env.NEXT_PUBLIC_HUBSPOT_SCRIPT_ID;

const isSentryTracesEnabled = clientTracesSampleRate > 0 || serverSampleRate > 0;

const sentryDebugEnabled = process.env.SENTRY_DEBUG === 'true';
const sentryOrganization = process.env.SENTRY_ORG || '';
const sentryProject = process.env.SENTRY_PROJECT || '';
const sentryAuthToken = process.env.SENTRY_AUTH_TOKEN || '';

if (isSentryEnabled) {
  if (sentryAuthToken === '') {
    throw Error("SENTRY_AUTH_TOKEN please ensure it's set during build time when using sentry!");
  }
  if (sentryOrganization === '' || sentryProject === '') {
    throw Error('SENTRY_ORG or SENTRY_PROJECT not set please check your environment variables!');
  }
}

// Content Security Policy (CSP) is a security standard that helps prevent cross-site scripting (XSS),
// clickjacking, and other code injection attacks resulting from execution of malicious content
// in the trusted web page context.
// For more information see https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Content-Security-Policy
// Known provider content security policies:
// For Stripe see https://docs.stripe.com/security/guide?csp=csp-js#content-security-policy
// Vercel Preview Environment see https://vercel.com/docs/workflow-collaboration/comments/specialized-usage#using-a-content-security-policy
// Entry session replay worker https://docs.sentry.io/platforms/javascript/session-replay/#content-security-policy-csp
// Important: 'unsafe-eval' is only used in development mode, when script is injected by Next.js

const lightweightCspHeader = `
  style-src 'report-sample' 'self' 'unsafe-inline' data: ${isPreview || isProduction ? 'https://vercel.live' : ''};
  object-src 'none';
  base-uri 'self';
  font-src 'self' data:${isPreview || isProduction ? ' https://vercel.live https://assets.vercel.com' : ''};
  frame-src 'self' https://js.stripe.com https://hooks.stripe.com https://www.googletagmanager.com${
    isPreview || isProduction ? ' https://vercel.live https://vercel.com' : ''
  };
  img-src 'self' https://wundergraph.com ${
    isPreview || isProduction ? ' https://vercel.live/ https://vercel.com *.pusher.com data: blob:' : ''
  } *.ads.linkedin.com *.google.com${isHubSpotEnabled ? ' *.hubspot.com' : ''};
   script-src 'report-sample' 'self' 'unsafe-inline' ${
     allowUnsafeEval ? "'unsafe-eval'" : ''
   } https://*.wundergraph.com https://js.stripe.com https://maps.googleapis.com https://plausible.io https://wundergraph.com https://static.reo.dev${
     isPreview || isProduction ? ' https://vercel.live https://vercel.com' : ''
   } ${
     isProduction
       ? [
           'https://www.googletagmanager.com',
           'https://snap.licdn.com',
           'https://cmp.osano.com',
           'https://googleads.g.doubleclick.net',
           'https://*.clarity.ms',
         ].join(' ')
       : ''
   }${isHubSpotEnabled ? ' *.hs-scripts.com *.hs-analytics.net *.hs-banner.com' : ''};
    manifest-src 'self';
    media-src 'self';
    worker-src 'self'${isSentryFeatureReplayEnabled ? ' blob:' : ''};
`;

/**
 * We can't enforce connect directives yet because the studio can connect to any public router.
 * Leave it open for now.
 */
// const fullCspHeader = `
//   default-src 'self' ${process.env.NEXT_PUBLIC_COSMO_STUDIO_URL} ${
//     process.env.NEXT_PUBLIC_COSMO_CP_URL
//   };
//   connect-src 'self' ${process.env.NEXT_PUBLIC_COSMO_STUDIO_URL} ${
//     process.env.NEXT_PUBLIC_COSMO_CP_URL
//   } https://*.wundergraph.com wss://*.wundergraph.com https://plausible.io https://api.stripe.com https://maps.googleapis.com ${
//     isPreview || isProduction
//       ? "https://vercel.live https://vercel.com *.pusher.com *.pusherapp.com"
//       : ""
//   };
//   ${lightweightCspHeader}
// `;

/** @type {import("next").NextConfig} */
const config = {
  output: 'standalone',
  images: {
    remotePatterns: [
      {
        protocol: 'https',
        hostname: 'wundergraph.com',
        pathname: '/images/**',
      },
    ],
  },
  // This is done to reduce the production build size
  // see: https://docs.sentry.io/platforms/javascript/guides/nextjs/configuration/tree-shaking/
  webpack: (config, { webpack, dev, isServer }) => {
    // Firefox doesn't handle eval-based source maps well (webpack/webpack#9267).
    // Replace Next.js's default EvalSourceMapDevToolPlugin with SourceMapDevToolPlugin
    // to generate proper source maps. Opt-in via NEXT_DEVTOOL=source-map.
    if (dev && !isServer && process.env.NEXT_DEVTOOL === 'source-map') {
      config.plugins = config.plugins.filter((plugin) => plugin.constructor.name !== 'EvalSourceMapDevToolPlugin');
      config.devtool = false;
      config.plugins.push(
        new webpack.SourceMapDevToolPlugin({
          filename: '[file].map',
          module: true,
          columns: true,
        }),
      );
    }

    config.plugins.push(
      new webpack.DefinePlugin({
        __SENTRY_TRACING__: !isSentryTracesEnabled,
        __RRWEB_EXCLUDE_IFRAME__: !isSentryFeatureReplayEnabled,
        __RRWEB_EXCLUDE_SHADOW_DOM__: !isSentryFeatureReplayEnabled,
        __SENTRY_EXCLUDE_REPLAY_WORKER__: !isSentryFeatureReplayEnabled,
      }),
    );

    config.resolve.alias = {
      ...config.resolve.alias,
      graphql$: 'graphql/index.js',
    };

    return config;
  },
  pageExtensions: ['md', 'mdoc', 'js', 'jsx', 'ts', 'tsx'],
  publicRuntimeConfig: {
    version: pkg.version,
  },
  async headers() {
    return [
      {
        source: '/(.*)',
        headers: [
          {
            key: 'X-Content-Type-Options',
            value: 'nosniff',
          },
          {
            key: 'X-Frame-Options',
            value: 'DENY',
          },
          {
            key: debugCSP ? 'Content-Security-Policy-Report-Only' : 'Content-Security-Policy',
            value: lightweightCspHeader.replace(/\n/g, ''),
          },
        ],
      },
    ];
  },
  async rewrites() {
    return [
      {
        source: '/ingest/static/:path*',
        destination: 'https://eu-assets.i.posthog.com/static/:path*',
      },
      {
        source: '/ingest/:path*',
        destination: 'https://eu.i.posthog.com/:path*',
      },
      {
        source: '/ingest/decide',
        destination: 'https://eu.i.posthog.com/decide',
      },
    ];
  },
  // This is required to support PostHog trailing slash API requests
  skipTrailingSlashRedirect: true,
};

const withOptionalSentryConfig = (org, project, config) =>
  withSentryConfig(config, {
    // For all available options, see:
    // https://github.com/getsentry/sentry-webpack-plugin#options

    org: org,
    project: project,
    sourcemaps: {
      disable: false,
      deleteSourcemapsAfterUpload: true,
    },

    telemetry: false,

    // Only print logs for uploading source maps in CI
    silent: !process.env.CI,

    // For all available options, see:
    // https://docs.sentry.io/platforms/javascript/guides/nextjs/manual-setup/

    // Upload a larger set of source maps for prettier stack traces (increases build time)
    widenClientFileUpload: true,

    // Uncomment to route browser requests to Sentry through a Next.js rewrite to circumvent ad-blockers.
    // This can increase your server load as well as your hosting bill.
    // Note: Check that the configured route will not match with your Next.js middleware, otherwise reporting of client-
    // side errors will fail.
    // tunnelRoute: "/monitoring",

    // Hides source maps from generated client bundles
    hideSourceMaps: true,
    reactComponentAnnotation: {
      enabled: true,
    },

    // Automatically tree-shake Sentry logger statements to reduce bundle size
    disableLogger: !sentryDebugEnabled,

    // Enables automatic instrumentation of Vercel Cron Monitors. (Does not yet work with App Router route handlers.)
    // See the following for more information:
    // https://docs.sentry.io/product/crons/
    // https://vercel.com/docs/cron-jobs
    automaticVercelMonitors: false,
  });

const withOptionalFeatures = (config) => {
  if (isSentryEnabled) {
    config = withOptionalSentryConfig(sentryOrganization, sentryProject, config);
  }
  return config;
};

export default withOptionalFeatures(withMarkdoc({ mode: 'static' })(config));
