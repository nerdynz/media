-- media's image table for databases partitioned by site (cliq). Needs create_partitions_for_table.
CREATE TABLE IF NOT EXISTS "public"."image" (
    "image_ulid" varchar(26) NOT NULL,
    "site_ulid" varchar(26) NOT NULL,
    "image" text,
    "original_width" numeric,
    "original_height" numeric,
    "top" numeric,
    "left" numeric,
    "scale" numeric,
    "crop_width" numeric,
    "crop_height" numeric,
    "date_created" timestamptz DEFAULT now(),
    "date_modified" timestamptz DEFAULT now(),
    "is_processed" boolean NOT NULL DEFAULT false,
    "is_single" boolean NOT NULL DEFAULT false,
    "size" bigint NOT NULL DEFAULT 0,
    "keeps_original" boolean NOT NULL DEFAULT false,
    PRIMARY KEY ("image_ulid", "site_ulid")
) PARTITION BY list(site_ulid);

call create_partitions_for_table('image');
