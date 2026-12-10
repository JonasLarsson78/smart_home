-- Scheman och timers kan gälla ett uttag ELLER en grupp.
-- (MySQL tillåter inte CHECK på kolumner med ON DELETE CASCADE, så "exakt en av dem" kontrolleras i API:t.)
ALTER TABLE schedules
  MODIFY plug_id INT UNSIGNED NULL,
  ADD COLUMN group_id INT UNSIGNED NULL AFTER plug_id,
  ADD KEY ix_schedules_group (group_id),
  ADD CONSTRAINT fk_schedules_group FOREIGN KEY (group_id) REFERENCES plug_groups (id) ON DELETE CASCADE;

ALTER TABLE timers
  MODIFY plug_id INT UNSIGNED NULL,
  ADD COLUMN group_id INT UNSIGNED NULL AFTER plug_id,
  ADD KEY ix_timers_group (group_id),
  ADD CONSTRAINT fk_timers_group FOREIGN KEY (group_id) REFERENCES plug_groups (id) ON DELETE CASCADE;
