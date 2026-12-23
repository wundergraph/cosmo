import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import { FastifyBaseLogger } from 'fastify';
import {
  type GenerateQueryResponse,
  GenerateQueryResponseSchema,
  SatisfiedOperationType,
} from '@wundergraph/cosmo-connect/dist/ai/v1/ai_pb';
import { create } from '@bufbuild/protobuf';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import * as z from 'zod';
import { Client, Code, ConnectError } from '@connectrpc/connect';
import Redlock from 'redlock';
import {
  OperationType,
  PromptToQueryService as PtQService,
  ResolveResponse,
  Schema,
  SchemaStatus,
} from '@wundergraph/cosmo-connect/dist/yoko/v1/prompt_to_query_pb';
import { traced } from '../tracing.js';
import * as schema from '../../db/schema.js';
import { FederatedGraphRepository } from '../repositories/FederatedGraphRepository.js';
import { OrganizationRepository } from '../repositories/OrganizationRepository.js';
import { PromptToQueryAllotmentRepository, ReservationInfo } from '../repositories/PromptToQueryAllotmentRepository.js';
import { retryWithBackoff } from '../util/timers.js';
import { AuthContext } from '../../types/index.js';
import { GraphKeyAuthContext } from './GraphApiTokenAuthenticator.js';

const validationSchema = z.object({
  version: z.string().uuid(),
  prompt: z.string().trim().min(1),
});

/**
 * How long `generateQuery` waits for a schema that is still indexing: 5 checks with 0.5 s, 1 s, 2 s and 2 s between
 * them, about 5.5 s in total. The router stops waiting for the control plane after 15 s, and the wait, `EnsureSchema`
 * and `Resolve` must all fit in that time.
 */
const indexWait = { attempts: 5, baseInterval: 500, maxInterval: 2000 };

class StillIndexingError extends Error {
  readonly code = EnumStatusCode.ERR;

  constructor() {
    super('Schema is being indexed');
  }
}

class SchemaIndexFailedError extends Error {
  readonly code = EnumStatusCode.ERR;

  constructor(readonly schema: Schema) {
    super('Prompt to Query could not index the schema');
  }
}

type SchemaIdResult =
  | { ok: true; schemaId: string | undefined }
  | { ok: false; error: StillIndexingError | SchemaIndexFailedError };

@traced
export class PromptToQueryService {
  constructor(
    private db: PostgresJsDatabase<typeof schema>,
    private logger: FastifyBaseLogger,
    private client: Client<typeof PtQService>,
    private lockAdapter: Redlock,
    private organizationId: string,
    private defaultBillingPlanId: string | undefined,
  ) {}

  async generateQuery(
    federatedGraphId: string,
    version: string,
    prompt: string,
    authContext: AuthContext | GraphKeyAuthContext,
    signal?: AbortSignal,
  ): Promise<GenerateQueryResponse> {
    // Ensure that the provided parameters are valid
    const parsed = validationSchema.safeParse({ version, prompt });
    if (!parsed.success) {
      return create(GenerateQueryResponseSchema, {
        response: {
          code: EnumStatusCode.ERR_BAD_REQUEST,
        },
      });
    }

    // Ensure that the feature has been enabled for the organization
    const orgRepo = new OrganizationRepository(this.logger, this.db, this.defaultBillingPlanId);
    const ptqFeature = await orgRepo.getEffectiveFeature({
      organizationId: this.organizationId,
      featureId: 'prompt-to-query',
    });
    if (!ptqFeature.enabled) {
      return create(GenerateQueryResponseSchema, {
        response: {
          code: EnumStatusCode.ERR_UPGRADE_PLAN,
          details: 'Prompt to Query not available with your current plan',
        },
      });
    }

    // Ensure that the feature terms have been accepted for the organization
    if (!(await orgRepo.isFeatureTermsAccepted(this.organizationId, 'prompt-to-query'))) {
      return create(GenerateQueryResponseSchema, {
        response: {
          code: EnumStatusCode.ERR,
          details: 'Prompt to Query not available with your current plan',
        },
      });
    }

    const federatedGraphRepository = new FederatedGraphRepository(this.logger, this.db, this.organizationId);
    const federatedGraph = await federatedGraphRepository.byId(federatedGraphId);
    if (!federatedGraph) {
      return create(GenerateQueryResponseSchema, {
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: 'Federated graph not found',
        },
      });
    }

    const schemaVersion = await federatedGraphRepository.getSdlBasedOnSchemaVersion({
      targetId: federatedGraph.targetId,
      schemaVersionId: parsed.data.version,
    });
    if (!schemaVersion?.clientSchema) {
      return create(GenerateQueryResponseSchema, {
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: 'Schema version not found for this federated graph',
        },
      });
    }

    // Invoke the `prompt to query` service
    try {
      const schemaIdResult = await this.getSchemaId(schemaVersion.clientSchema, signal);
      if (!schemaIdResult.ok) {
        const { error } = schemaIdResult;
        if (error instanceof SchemaIndexFailedError) {
          this.logger.error({ schemaId: error.schema.schemaId, lastError: error.schema.lastError }, error.message);
        }

        return create(GenerateQueryResponseSchema, {
          response: {
            code: error.code,
            details: error.message,
          },
        });
      }

      const { schemaId } = schemaIdResult;
      if (!schemaId) {
        return create(GenerateQueryResponseSchema, {
          response: {
            code: EnumStatusCode.ERR_NOT_FOUND,
            details: 'Schema not found',
          },
        });
      }

      const allotmentRepo = new PromptToQueryAllotmentRepository(
        this.logger,
        this.db,
        this.organizationId,
        this.lockAdapter,
        this.defaultBillingPlanId,
      );
      const reservationResult = await allotmentRepo.reserveRequest(
        'auth' in authContext ? authContext.userId : undefined,
      );

      if (!reservationResult.ok) {
        return create(GenerateQueryResponseSchema, {
          response: {
            code: EnumStatusCode.ERR_LIMIT_REACHED,
            details: reservationResult.details,
          },
        });
      }

      try {
        const resolveResponse = await this.client.resolve({ schemaId, prompt: parsed.data.prompt }, { signal });
        return PromptToQueryService.createResponse(resolveResponse);
      } catch (e) {
        // The service failed, so the request did not use the allotment. A response without a query still did.
        if (reservationResult.reservation) {
          await this.refundRequest(allotmentRepo, reservationResult.reservation);
        }

        this.logger.error(e, 'Failed to execute Prompt to Query due an unexpected error');
      }
    } catch (e) {
      this.logger.error(e, 'Failed to execute Prompt to Query due an unexpected error');
    }

    // Catchall
    return create(GenerateQueryResponseSchema, {
      response: {
        code: EnumStatusCode.ERR,
        details: 'Failed to generate query from the provided prompt',
      },
    });
  }

  /**
   * Returns the ID of the index for the schema, and starts indexing when no index exists. Cosmo does not index schemas
   * on composition, so the first request for a new client schema waits here for indexing to finish.
   */
  private async getSchemaId(schemaSDL: string, signal?: AbortSignal): Promise<SchemaIdResult> {
    const { schema } = await this.client.ensureSchema({ sdl: schemaSDL }, { signal });
    if (schema?.status !== SchemaStatus.INDEXING) {
      return PromptToQueryService.indexedSchemaId(schema);
    }

    try {
      // `retryWithBackoff` retries only thrown errors, so a schema that is still indexing is thrown here.
      const indexedSchema = await retryWithBackoff(
        async (abortSignal) => {
          const resp = await this.client.getSchema({ schemaId: schema.schemaId }, { signal: abortSignal });
          if (resp.schema?.status === SchemaStatus.INDEXING) {
            throw new StillIndexingError();
          }

          return resp.schema;
        },
        { ...indexWait, signal, shouldRetry: PromptToQueryService.isRetryableError },
      );

      return PromptToQueryService.indexedSchemaId(indexedSchema);
    } catch (e) {
      if (e instanceof StillIndexingError) {
        return { ok: false, error: e };
      }

      throw e;
    }
  }

  /**
   *  A failed refund only leaves the request counted, so it is logged instead of hiding why the service failed.
   */
  private async refundRequest(allotmentRepo: PromptToQueryAllotmentRepository, reservation: ReservationInfo) {
    try {
      await allotmentRepo.refundRequest(reservation);
    } catch (e) {
      this.logger.error(
        { err: e, usageIds: reservation.usages.map(({ usageId }) => usageId) },
        'Failed to refund a Prompt to Query request after the service failed',
      );
    }
  }

  private static indexedSchemaId(schema: Schema | undefined): SchemaIdResult {
    if (schema?.status === SchemaStatus.FAILED) {
      return { ok: false, error: new SchemaIndexFailedError(schema) };
    }

    return { ok: true, schemaId: schema?.schemaId };
  }

  private static isRetryableError(error: unknown) {
    if (error instanceof ConnectError) {
      return error.code === Code.Unknown || error.code === Code.Unavailable;
    }

    return error instanceof StillIndexingError;
  }

  private static getOperationType(type: OperationType): SatisfiedOperationType {
    switch (type) {
      case OperationType.QUERY: {
        return SatisfiedOperationType.QUERY;
      }
      case OperationType.MUTATION: {
        return SatisfiedOperationType.MUTATION;
      }
      case OperationType.SUBSCRIPTION: {
        return SatisfiedOperationType.SUBSCRIPTION;
      }
    }

    return SatisfiedOperationType.QUERY;
  }

  private static createResponse(response: ResolveResponse): GenerateQueryResponse {
    if (!response.query) {
      let failureDetails = 'It was not possible to generate a query from the provided prompt';
      if (response.errors?.length) {
        failureDetails += ':';
        for (const err of response.errors) {
          failureDetails += `\n - ${err.message}`;
        }
      }

      return create(GenerateQueryResponseSchema, {
        response: {
          code: EnumStatusCode.ERR,
          details: failureDetails,
        },
      });
    }

    const generated = response.query;
    return create(GenerateQueryResponseSchema, {
      response: { code: EnumStatusCode.OK },
      query: {
        description: generated.description,
        document: generated.document,
        operationName: generated.operationName,
        operationType: PromptToQueryService.getOperationType(generated.operationType),
        variablesSchema: generated.variablesSchema,
      },
    });
  }
}
