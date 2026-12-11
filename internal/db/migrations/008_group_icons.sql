-- Ikon för grupper: en emoji ("🛋️") eller namnet på en ikon i appens ikonbibliotek ("sofa").
ALTER TABLE plug_groups ADD COLUMN icon VARCHAR(64) NULL AFTER name;
