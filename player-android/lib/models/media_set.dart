import 'json_helpers.dart';

class MediaSet {
  final int id;
  final String name;
  final String rootPath;
  final String coverThumbnailPath;
  final DateTime? createdAt;

  /// Personal library preference from GET /api/v1/sets. Hidden sets stay
  /// playable; the library grid and the Sets list omit them.
  final bool hidden;

  const MediaSet(
      {required this.id,
      required this.name,
      required this.rootPath,
      required this.coverThumbnailPath,
      this.createdAt,
      this.hidden = false});

  factory MediaSet.fromJson(Map<String, dynamic> json) => MediaSet(
      id: json['id'] as int? ?? 0,
      name: json['name'] as String? ?? '',
      rootPath: json['root_path'] as String? ?? '',
      coverThumbnailPath: json['cover_thumbnail_path'] as String? ?? '',
      createdAt: dateTimeFromJson(json['created_at']),
      hidden: json['hidden'] == true);

  MediaSet withHidden(bool value) => MediaSet(
      id: id,
      name: name,
      rootPath: rootPath,
      coverThumbnailPath: coverThumbnailPath,
      createdAt: createdAt,
      hidden: value);

  Map<String, dynamic> toJson() => {
        'id': id,
        'name': name,
        'root_path': rootPath,
        'cover_thumbnail_path': coverThumbnailPath,
        'created_at': dateTimeToJson(createdAt),
        'hidden': hidden
      };
}
