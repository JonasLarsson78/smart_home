-- Lampor från Govee Home-appen (t.ex. en lamplist bakom TV:n). De styrs via Govees moln.
CREATE TABLE lights (
  id          INT UNSIGNED NOT NULL AUTO_INCREMENT,
  name        VARCHAR(100) NOT NULL,
  app_name    VARCHAR(100) NULL,
  device      VARCHAR(64)  NOT NULL, -- Govees id, t.ex. 1D:AB:DA:B9:81:46:0F:20
  sku         VARCHAR(32)  NOT NULL, -- modell, t.ex. H6099
  created_at  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  UNIQUE KEY uq_lights_device (device),
  UNIQUE KEY uq_lights_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- Lampor i grupper, i ordning. De följer gruppen: på när gruppen slås på, av när den slås av.
-- brightness/color/kelvin sätts när gruppen slås på; NULL = lampan behåller sin inställning.
CREATE TABLE plug_group_light_members (
  group_id    INT UNSIGNED      NOT NULL,
  light_id    INT UNSIGNED      NOT NULL,
  position    INT UNSIGNED      NOT NULL,
  brightness  TINYINT UNSIGNED  NULL,
  color       CHAR(7)           NULL,
  kelvin      SMALLINT UNSIGNED NULL,
  PRIMARY KEY (group_id, light_id),
  KEY ix_plug_group_light_members_light (light_id),
  CONSTRAINT fk_pglm_group FOREIGN KEY (group_id) REFERENCES plug_groups (id) ON DELETE CASCADE,
  CONSTRAINT fk_pglm_light FOREIGN KEY (light_id) REFERENCES lights (id)      ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
