CREATE TYPE "public"."hub_grant_kind" AS ENUM('agent', 'work');--> statement-breakpoint
ALTER TYPE "public"."organization_role" ADD VALUE 'hub-admin';--> statement-breakpoint
ALTER TYPE "public"."organization_role" ADD VALUE 'hub-editor';--> statement-breakpoint
ALTER TYPE "public"."organization_role" ADD VALUE 'hub-viewer';--> statement-breakpoint
CREATE TABLE IF NOT EXISTS "hub_grants" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"kind" "hub_grant_kind" NOT NULL,
	"user_id" uuid NOT NULL,
	"organization_id" uuid NOT NULL,
	"parent_id" uuid,
	"is_agent" boolean NOT NULL,
	"user_full_name" text NOT NULL,
	"idp_alias" text,
	"name" text,
	"actions" text[] NOT NULL,
	"graphs" jsonb NOT NULL,
	"secret_hash" text,
	"expires_at" timestamp with time zone NOT NULL,
	"last_used_at" timestamp with time zone,
	"revoked_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "hub_grants_secret_hash_unique" UNIQUE("secret_hash"),
	CONSTRAINT "hubg_agent_has_secret_check" CHECK (("hub_grants"."kind" = 'agent') = ("hub_grants"."secret_hash" IS NOT NULL)),
	CONSTRAINT "hubg_agent_has_name_check" CHECK ("hub_grants"."kind" <> 'agent' OR "hub_grants"."name" IS NOT NULL)
);
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS "hub_graph_links" (
	"organization_id" uuid NOT NULL,
	"hub_graph_id" uuid NOT NULL,
	"federated_graph_id" uuid NOT NULL,
	CONSTRAINT "hub_graph_links_organization_id_hub_graph_id_pk" PRIMARY KEY("organization_id","hub_graph_id")
);
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS "user_sign_ins" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"user_id" uuid NOT NULL,
	"idp_alias" text,
	"signed_in_at" timestamp with time zone NOT NULL,
	CONSTRAINT "usi_user_id_idp_alias_unique" UNIQUE NULLS NOT DISTINCT("user_id","idp_alias")
);
--> statement-breakpoint
ALTER TABLE "audit_logs" ADD COLUMN "agent_name" text;--> statement-breakpoint
ALTER TABLE "audit_logs" ADD COLUMN "source" text DEFAULT 'cosmo' NOT NULL;--> statement-breakpoint
ALTER TABLE "audit_logs" ADD COLUMN "occurred_at" timestamp with time zone;--> statement-breakpoint
ALTER TABLE "organization_group_rules" ADD COLUMN "is_limited" boolean DEFAULT false NOT NULL;--> statement-breakpoint
DO $$ BEGIN
 ALTER TABLE "hub_grants" ADD CONSTRAINT "hub_grants_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
EXCEPTION
 WHEN duplicate_object THEN null;
END $$;
--> statement-breakpoint
DO $$ BEGIN
 ALTER TABLE "hub_grants" ADD CONSTRAINT "hub_grants_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
EXCEPTION
 WHEN duplicate_object THEN null;
END $$;
--> statement-breakpoint
DO $$ BEGIN
 ALTER TABLE "hub_grants" ADD CONSTRAINT "hub_grants_parent_id_hub_grants_id_fk" FOREIGN KEY ("parent_id") REFERENCES "public"."hub_grants"("id") ON DELETE cascade ON UPDATE no action;
EXCEPTION
 WHEN duplicate_object THEN null;
END $$;
--> statement-breakpoint
DO $$ BEGIN
 ALTER TABLE "hub_graph_links" ADD CONSTRAINT "hub_graph_links_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
EXCEPTION
 WHEN duplicate_object THEN null;
END $$;
--> statement-breakpoint
DO $$ BEGIN
 ALTER TABLE "hub_graph_links" ADD CONSTRAINT "hub_graph_links_federated_graph_id_federated_graphs_id_fk" FOREIGN KEY ("federated_graph_id") REFERENCES "public"."federated_graphs"("id") ON DELETE cascade ON UPDATE no action;
EXCEPTION
 WHEN duplicate_object THEN null;
END $$;
--> statement-breakpoint
DO $$ BEGIN
 ALTER TABLE "user_sign_ins" ADD CONSTRAINT "user_sign_ins_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
EXCEPTION
 WHEN duplicate_object THEN null;
END $$;
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "hubg_user_id_idx" ON "hub_grants" USING btree ("user_id");--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "hubg_organization_id_idx" ON "hub_grants" USING btree ("organization_id");--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "hubg_parent_id_idx" ON "hub_grants" USING btree ("parent_id");--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "hubgl_federated_graph_id_idx" ON "hub_graph_links" USING btree ("federated_graph_id");