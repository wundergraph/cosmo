import { PlatformEventName } from '@wundergraph/cosmo-connect/dist/notifications/events_pb';
import pino from 'pino';
import axios, { AxiosError, AxiosInstance } from 'axios';
import axiosRetry, { exponentialDelay } from 'axios-retry';
import { HttpsProxyAgent } from 'https-proxy-agent';
import { webhookAxiosRetryCond } from '../util.js';
import { traced } from '../tracing.js';
import { makeWebhookRequest } from './utils.js';

interface User {
  user_id: string;
  user_email: string;
  user_first_name?: string;
  user_last_name?: string;
  utm_source?: string;
  utm_medium?: string;
  utm_campaign?: string;
  utm_content?: string;
  utm_term?: string;
  company_name?: string;
  use_case?: string;
  current_setup?: string;
  marketing_opt_in?: boolean;
}

interface ApolloMigrate {
  federated_graph?: {
    id: string;
    name: string;
  };
  actor_id?: string;
}

interface GraphsChanged {
  organization: { id: string };
}

interface GraphSchemaUpdated {
  organization: { id: string };
  graph: { id: string };
}

interface EventMap {
  [PlatformEventName.USER_REGISTER_SUCCESS]: User;
  [PlatformEventName.APOLLO_MIGRATE_INIT]: ApolloMigrate;
  [PlatformEventName.APOLLO_MIGRATE_SUCCESS]: ApolloMigrate;
  [PlatformEventName.USER_DELETE_SUCCESS]: User;
  [PlatformEventName.GRAPHS_CHANGED]: GraphsChanged;
  [PlatformEventName.GRAPH_SCHEMA_UPDATED]: GraphSchemaUpdated;
}

export type EventType<T extends keyof EventMap> = {
  name: T;
  data: EventMap[T];
};

export interface IPlatformWebhookService {
  send<T extends keyof EventMap>(eventName: T, eventData: EventMap[T]): Promise<void>;
}

@traced
export class PlatformWebhookService implements IPlatformWebhookService {
  private url: string;
  private key: string;
  private logger: pino.Logger;
  private httpClient: AxiosInstance;

  constructor(webhookURL = '', webhookKey = '', logger: pino.Logger, proxyUrl?: string) {
    this.url = webhookURL;
    this.key = webhookKey;
    this.logger = logger;

    let agent: HttpsProxyAgent<string> | undefined;
    if (proxyUrl) {
      try {
        agent = new HttpsProxyAgent(proxyUrl);
      } catch (e) {
        logger.error(e, 'Could not create proxy agent');
      }
    }

    this.httpClient = axios.create({
      httpAgent: agent,
      httpsAgent: agent,
      timeout: 10_000,
    });
    axiosRetry(this.httpClient, {
      retries: 6,
      retryCondition: webhookAxiosRetryCond,
      retryDelay: (retryCount, error) => {
        return exponentialDelay(retryCount, error, 1000);
      },
      shouldResetTimeout: true,
    });
  }

  async send<T extends keyof EventMap>(eventName: T, eventData: EventMap[T]) {
    if (!this.url) {
      return;
    }

    const logger = this.logger.child({ eventName: PlatformEventName[eventName] });

    const data = {
      version: 1,
      event: PlatformEventName[eventName],
      payload: eventData,
    };

    // @TODO Use a queue to send the events
    try {
      await makeWebhookRequest(this.httpClient, data, this.url, this.key);
    } catch (error) {
      if (error instanceof AxiosError) {
        logger.error(
          { statusCode: error.response?.status, message: error.message },
          'Could not send platform webhook event',
        );
      } else {
        logger.error(error, 'Could not send platform webhook event');
      }
    }
  }
}

@traced
export class MockPlatformWebhookService implements IPlatformWebhookService {
  public sentEvents: Array<{ eventName: keyof EventMap; eventPayload: any }> = [];

  send<T extends keyof EventMap>(eventName: T, eventPayload: EventMap[T]) {
    this.sentEvents.push({ eventName, eventPayload });
    return Promise.resolve();
  }
}
