ALTER TABLE application_test_cases DROP COLUMN input_json;
ALTER TABLE application_test_cases DROP COLUMN interrupts_json;
ALTER TABLE application_test_cases DROP COLUMN expect_status;
ALTER TABLE application_test_cases DROP COLUMN expected_output_json;
ALTER TABLE application_test_cases DROP COLUMN output_match_mode;
ALTER TABLE application_test_cases DROP COLUMN expected_error_code;
ALTER TABLE application_test_cases ADD COLUMN code text NOT NULL DEFAULT '';
