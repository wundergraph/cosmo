import { ApiKeyGenerator } from '../core/services/ApiGenerator.js';

const getConfig = () => {
  return {
    realm: process.env.KC_REALM || 'cosmo',
    loginRealm: process.env.KC_LOGIN_REALM || 'master',
    adminUser: process.env.KC_ADMIN_USER || 'admin',
    adminPassword: process.env.KC_ADMIN_PASSWORD || 'changeme',
    clientId: process.env.KC_CLIENT_ID || 'studio',
    apiUrl: process.env.KC_API_URL || 'http://localhost:8080',

    apiKey: process.env.API_KEY || ApiKeyGenerator.generate(),

    userEmail: process.env.USER_EMAIL || 'foo@wundergraph.com',
    userPassword: process.env.USER_PASSWORD || 'wunder@123',
    userFirstName: process.env.USER_FIRST_NAME || 'foo',
    userLastName: process.env.USER_LAST_NAME || 'bar',

    organizationName: process.env.ORGANIZATION_NAME || 'wundergraph',
    organizationSlug: process.env.ORGANIZATION_SLUG || 'wundergraph',

    databaseConnectionUrl: process.env.DB_URL || 'postgresql://postgres:changeme@localhost:5432/controlplane',
    databaseTlsCa: process.env.DB_TLS_CA,
    databaseTlsCert: process.env.DB_TLS_CERT,
    databaseTlsKey: process.env.DB_TLS_KEY,

    defaultPlan: process.env.DEFAULT_PLAN,

    redis: {
      host: process.env.REDIS_HOST || 'localhost',
      port: process.env.REDIS_PORT || 6379,
      password: process.env.REDIS_PASSWORD,
      tls:
        process.env.REDIS_TLS_CERT || process.env.REDIS_TLS_KEY || process.env.REDIS_TLS_CA
          ? {
              cert: process.env.REDIS_TLS_CERT,
              key: process.env.REDIS_TLS_KEY,
              ca: process.env.REDIS_TLS_CA,
            }
          : undefined,
    },

    webhookUrl: process.env.WEBHOOK_URL,
    webhookSecret: process.env.WEBHOOK_SECRET,
    webhookProxyUrl: process.env.WEBHOOK_PROXY_URL,
    hubWebhookUrl: process.env.HUB_WEBHOOK_URL,
    hubWebhookSecret: process.env.HUB_WEBHOOK_SECRET,

    s3Storage: {
      url: process.env.S3_STORAGE_URL || 'http://minio:changeme@localhost:10000/cosmo',
      endpoint: process.env.S3_ENDPOINT,
      region: process.env.S3_REGION || 'auto',
      username: process.env.S3_ACCESS_KEY_ID,
      password: process.env.S3_SECRET_ACCESS_KEY,
      forcePathStyle: process.env.S3_FORCE_PATH_STYLE === undefined ? true : process.env.S3_FORCE_PATH_STYLE === 'true',
    },

    s3StorageFailover: process.env.S3_FAILOVER_STORAGE_URL
      ? {
          url: process.env.S3_FAILOVER_STORAGE_URL,
          endpoint: process.env.S3_FAILOVER_ENDPOINT,
          region: process.env.S3_FAILOVER_REGION || 'auto',
          username: process.env.S3_FAILOVER_ACCESS_KEY_ID,
          password: process.env.S3_FAILOVER_SECRET_ACCESS_KEY,
          forcePathStyle:
            process.env.S3_FAILOVER_FORCE_PATH_STYLE === undefined
              ? true
              : process.env.S3_FAILOVER_FORCE_PATH_STYLE === 'true',
        }
      : undefined,

    cdnBaseUrl: process.env.CDN_BASE_URL,
    admissionJwtSecret: process.env.AUTH_ADMISSION_JWT_SECRET,
  };
};

export { getConfig };
