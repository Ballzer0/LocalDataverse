BEGIN;
-- Discovery only: no record route or scalar mutation is enabled.
ALTER TABLE catalog_attributes
    ADD COLUMN datetime_behavior text,
    ADD COLUMN datetime_format text,
    ADD COLUMN datetime_min_supported_value timestamptz,
    ADD COLUMN datetime_max_supported_value timestamptz,
    ADD COLUMN datetime_can_change_value boolean,
    ADD COLUMN datetime_can_change_can_be_changed boolean,
    ADD COLUMN datetime_can_change_managed_property_name text,
    ADD CONSTRAINT datetime_facets_require_datetime CHECK (
        attribute_type='DateTime' OR (datetime_behavior IS NULL AND datetime_format IS NULL
        AND datetime_min_supported_value IS NULL AND datetime_max_supported_value IS NULL
        AND datetime_can_change_value IS NULL AND datetime_can_change_can_be_changed IS NULL
        AND datetime_can_change_managed_property_name IS NULL)
    ),
    ADD CONSTRAINT datetime_behavior_supported CHECK (datetime_behavior IN ('UserLocal','DateOnly','TimeZoneIndependent')),
    ADD CONSTRAINT datetime_format_supported CHECK (datetime_format IN ('DateOnly','DateAndTime')),
    ADD CONSTRAINT datetime_behavior_format_compatible CHECK (datetime_behavior<>'DateOnly' OR datetime_format<>'DateAndTime'),
    ADD CONSTRAINT datetime_min_supported_range CHECK (datetime_min_supported_value >= TIMESTAMPTZ '1753-01-01 00:00:00+00' AND datetime_min_supported_value < TIMESTAMPTZ '10000-01-01 00:00:00+00'),
    ADD CONSTRAINT datetime_max_supported_range CHECK (datetime_max_supported_value >= TIMESTAMPTZ '1753-01-01 00:00:00+00' AND datetime_max_supported_value < TIMESTAMPTZ '10000-01-01 00:00:00+00'),
    ADD CONSTRAINT datetime_supported_order CHECK (datetime_min_supported_value <= datetime_max_supported_value),
    ADD CONSTRAINT datetime_can_change_complete CHECK (
        (datetime_can_change_value IS NULL AND datetime_can_change_can_be_changed IS NULL AND datetime_can_change_managed_property_name IS NULL) OR
        (datetime_can_change_value IS NOT NULL AND datetime_can_change_can_be_changed IS NOT NULL
         AND datetime_can_change_managed_property_name IS NOT NULL
         AND datetime_can_change_managed_property_name ~ '^[a-z][a-z0-9_]{0,127}$')
    );
COMMIT;
