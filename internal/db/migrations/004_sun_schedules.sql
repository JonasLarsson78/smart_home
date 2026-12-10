-- Scheman efter solen: antingen time_of_day ELLER sun_event (+ offset_minutes).
ALTER TABLE schedules
  MODIFY time_of_day CHAR(5) NULL,
  ADD COLUMN sun_event VARCHAR(16) NULL AFTER time_of_day,           -- sunrise | sunset
  ADD COLUMN offset_minutes SMALLINT NOT NULL DEFAULT 0 AFTER sun_event; -- t.ex. -30 = 30 min före
