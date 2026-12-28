CREATE TABLE IF NOT EXISTS "prompt_to_query_allotments" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"organization_id" uuid NOT NULL,
	"organization_member_id" uuid NOT NULL,
	"limit" integer NOT NULL,
	"reset_window_seconds" integer NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone,
	CONSTRAINT "ptqa_limit_check" CHECK ("prompt_to_query_allotments"."limit" >= 0),
	CONSTRAINT "ptqa_reset_window_check" CHECK ("prompt_to_query_allotments"."reset_window_seconds" > 0)
);
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS "prompt_to_query_usages" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"organization_id" uuid NOT NULL,
	"allotment_id" uuid,
	"window_started_at" timestamp with time zone NOT NULL,
	"used" integer NOT NULL
);
--> statement-breakpoint
DO $$ BEGIN
 ALTER TABLE "prompt_to_query_allotments" ADD CONSTRAINT "prompt_to_query_allotments_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
EXCEPTION
 WHEN duplicate_object THEN null;
END $$;
--> statement-breakpoint
DO $$ BEGIN
 ALTER TABLE "prompt_to_query_allotments" ADD CONSTRAINT "prompt_to_query_allotments_organization_member_id_organization_members_id_fk" FOREIGN KEY ("organization_member_id") REFERENCES "public"."organization_members"("id") ON DELETE cascade ON UPDATE no action;
EXCEPTION
 WHEN duplicate_object THEN null;
END $$;
--> statement-breakpoint
DO $$ BEGIN
 ALTER TABLE "prompt_to_query_usages" ADD CONSTRAINT "prompt_to_query_usages_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
EXCEPTION
 WHEN duplicate_object THEN null;
END $$;
--> statement-breakpoint
DO $$ BEGIN
 ALTER TABLE "prompt_to_query_usages" ADD CONSTRAINT "prompt_to_query_usages_allotment_id_prompt_to_query_allotments_id_fk" FOREIGN KEY ("allotment_id") REFERENCES "public"."prompt_to_query_allotments"("id") ON DELETE cascade ON UPDATE no action;
EXCEPTION
 WHEN duplicate_object THEN null;
END $$;
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "ptqa_organization_id_idx" ON "prompt_to_query_allotments" USING btree ("organization_id");--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS "ptqa_unique_member" ON "prompt_to_query_allotments" USING btree ("organization_member_id");--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS "ptqu_unique_organization" ON "prompt_to_query_usages" USING btree ("organization_id") WHERE "prompt_to_query_usages"."allotment_id" IS NULL;--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS "ptqu_unique_allotment" ON "prompt_to_query_usages" USING btree ("allotment_id") WHERE "prompt_to_query_usages"."allotment_id" IS NOT NULL;