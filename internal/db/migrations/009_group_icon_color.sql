-- Färg på gruppens ikon, som hexfärg (#f59e0b).
ALTER TABLE plug_groups ADD COLUMN icon_color VARCHAR(9) NULL AFTER icon;
