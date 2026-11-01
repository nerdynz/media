-- media's file table for databases partitioned by site (cliq). Needs create_partitions_for_table.
CREATE TABLE IF NOT EXISTS "public"."file" (
    "file_ulid" varchar(26) NOT NULL,
    "site_ulid" varchar(26) NOT NULL,
    "filename" text NOT NULL,
    "path" text NOT NULL,
    "content_type" text NOT NULL,
    "size" bigint NOT NULL,
    "sha256" char(64) NOT NULL,
    "date_created" timestamptz NOT NULL DEFAULT now(),
    "date_modified" timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY ("file_ulid", "site_ulid")
) PARTITION BY list(site_ulid);

call create_partitions_for_table('file');
