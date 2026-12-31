-- for apps whose image table came from an earlier image.up.sql: single images (Image.IsSingle) get one
-- compressed crop instead of every size. Works on both the plain and the site partitioned table.
ALTER TABLE "public"."image" ADD COLUMN IF NOT EXISTS "is_single" boolean NOT NULL DEFAULT false;
