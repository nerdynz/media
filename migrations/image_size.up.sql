-- for apps whose image table came from an earlier image.up.sql: every byte stored for an image (the
-- original and its crops). Existing rows start at 0 until Service.Reconcile measures them. Works on
-- both the plain and the site partitioned table.
ALTER TABLE "public"."image" ADD COLUMN IF NOT EXISTS "size" bigint NOT NULL DEFAULT 0;
