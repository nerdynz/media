-- for apps whose image table came from an earlier image.up.sql: App images uploaded with keepOriginal
-- keep the upload beside their compressed webp. Works on both the plain and the site partitioned table.
ALTER TABLE "public"."image" ADD COLUMN IF NOT EXISTS "keeps_original" boolean NOT NULL DEFAULT false;
