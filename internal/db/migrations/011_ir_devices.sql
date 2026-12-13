-- IR-apparater (TV, soundbar, Apple TV ...) som lagts till under en IR-dosa i Smart Life-appen.
-- De styrs via Tuya-molnet, eftersom fjärrkontrollernas koder bara finns där.
CREATE TABLE ir_devices (
  id          INT UNSIGNED NOT NULL AUTO_INCREMENT,
  name        VARCHAR(100) NOT NULL,
  app_name    VARCHAR(100) NULL,
  device_id   VARCHAR(64)  NOT NULL,
  category    VARCHAR(32)  NOT NULL, -- infrared_tv, infrared_box, ...
  product     VARCHAR(100) NOT NULL DEFAULT '',
  created_at  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  UNIQUE KEY uq_ir_devices_device_id (device_id),
  UNIQUE KEY uq_ir_devices_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- IR-apparater i grupper, i ordning (koderna skickas en i taget). on_keys/off_keys är knapparna
-- som trycks i tur och ordning när gruppen slås på/av, kommaseparerade: "power", "menu,ok" ...
-- Tomt = inget.
CREATE TABLE plug_group_ir_members (
  group_id  INT UNSIGNED NOT NULL,
  ir_id     INT UNSIGNED NOT NULL,
  position  INT UNSIGNED NOT NULL,
  on_keys   VARCHAR(255) NOT NULL DEFAULT 'power',
  off_keys  VARCHAR(255) NOT NULL DEFAULT 'power',
  PRIMARY KEY (group_id, ir_id),
  KEY ix_plug_group_ir_members_ir (ir_id),
  CONSTRAINT fk_pgim_group FOREIGN KEY (group_id) REFERENCES plug_groups (id) ON DELETE CASCADE,
  CONSTRAINT fk_pgim_ir    FOREIGN KEY (ir_id)    REFERENCES ir_devices (id)  ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
