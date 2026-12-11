-- Namnet uttaget har i Tuya-/Smart Life-appen, senast det synkades.
-- Så länge name = app_name följer namnet appen; har det bytts via API:t behålls det.
ALTER TABLE plugs ADD COLUMN app_name VARCHAR(100) NULL AFTER name;
