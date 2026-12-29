import { and, asc, desc, eq, inArray, not } from 'drizzle-orm';
import { z } from 'zod';
import type { DB } from '../../db/index.js';
import { billingPlans, billingSubscriptions, organizationBilling, SubscriptionStatus } from '../../db/schema.js';
import { BillingPlanDTO } from '../../types/index.js';
import { BillingService } from '../services/BillingService.js';
import { traced } from '../tracing.js';

/** The statuses of a subscription that Stripe still bills, or will bill once its trial ends. */
const liveSubscriptionStatuses: SubscriptionStatus[] = ['active', 'trialing', 'past_due'];

export const billingSchema = z.object({
  plans: z.record(
    z.string(),
    z.object({
      name: z.string(),
      price: z.number(),
      active: z.boolean(),
      weight: z.number(),
      stripePriceId: z.string().optional(),
      features: z.array(
        z.object({
          id: z.string(),
          description: z.string().optional(),
          limit: z.number().optional(),
        }),
      ),
    }),
  ),
});
/**
 * BillingRepository for billing related operations.
 */
@traced
export class BillingRepository {
  constructor(private db: DB) {}

  public async listPlans(): Promise<BillingPlanDTO[]> {
    const plans = await this.db.query.billingPlans.findMany({
      where: eq(billingPlans.active, true),
      columns: {
        id: true,
        name: true,
        price: true,
        stripePriceId: true,
        features: true,
      },
      orderBy: [asc(billingPlans.weight)],
    });

    return plans.map(({ features, ...plan }) => {
      return {
        ...plan,
        features: features.filter(({ description }) => !!description) as unknown as {
          id: string;
          description: string;
          limit?: number;
        }[],
      };
    });
  }

  public getPlanById(id: string) {
    return this.db.query.billingPlans.findFirst({
      where: eq(billingPlans.id, id),
    });
  }

  public insertPlan(planId: string | null, organizationId: string) {
    return this.db
      .insert(organizationBilling)
      .values({
        plan: planId,
        organizationId,
      })
      .onConflictDoUpdate({
        target: organizationBilling.organizationId,
        set: {
          plan: planId,
        },
      });
  }

  public async setPlan(planId: string | null, organizationId: string) {
    await this.db
      .update(organizationBilling)
      .set({
        plan: planId,
      })
      .where(eq(organizationBilling.organizationId, organizationId));
  }

  public getPlanByPriceId(priceId: string) {
    return this.db.query.billingPlans.findFirst({
      where: and(eq(billingPlans.stripePriceId, priceId), not(eq(billingPlans.active, false))),
    });
  }

  public async getActiveSubscriptionOfOrganization(organizationId: string) {
    const subscription = await this.db.query.billingSubscriptions.findFirst({
      where: and(
        eq(billingSubscriptions.organizationId, organizationId),
        not(eq(billingSubscriptions.status, 'canceled')),
      ),
      columns: {
        id: true,
      },
    });

    return subscription;
  }

  /**
   * The organization's most recently created live subscription, or its most recently created subscription if none is
   * live. Rows of ended subscriptions can remain: a checkout whose payment fails leaves an `incomplete_expired` row,
   * which must not hide an older active subscription.
   */
  public getCurrentSubscriptionOfOrganization(organizationId: string) {
    return this.db.query.billingSubscriptions.findFirst({
      where: eq(billingSubscriptions.organizationId, organizationId),
      columns: {
        status: true,
        trialEnd: true,
        currentPeriodStart: true,
        currentPeriodEnd: true,
        cancelAtPeriodEnd: true,
        cancelAt: true,
        canceledAt: true,
      },
      orderBy: [
        desc(inArray(billingSubscriptions.status, liveSubscriptionStatuses)),
        desc(billingSubscriptions.createdAt),
      ],
    });
  }

  public async cancelSubscription(organizationId: string) {
    const billingService = new BillingService(this.db, this);

    const subscription = await this.getActiveSubscriptionOfOrganization(organizationId);
    if (!subscription) {
      return;
    }

    await billingService.cancelSubscription(organizationId, subscription.id, 'Deleted by api');
  }
}
