import {
  type ArgumentName,
  type DirectiveName,
  type FieldName,
  type SubgraphName,
  type TypeName,
} from '../../types/types';

export type SingleSubgraphInputFieldOneOfWarningParams = {
  fieldName: FieldName;
  subgraphName: SubgraphName;
  typeName: TypeName;
};

export type SingleFederatedInputFieldOneOfWarningParams = {
  fieldName: FieldName;
  typeName: TypeName;
};

export type InvalidRepeatedComposedDirectiveWarningParams = {
  directiveCoords: string;
  directiveName: DirectiveName;
  printedDirective: string;
};

export type ProvidesOnUnionWarningParams = {
  directiveCoords: string;
  fieldSet: string;
  namedTypeName: TypeName;
  subgraphName: SubgraphName;
};

export type ProvidesWithInterfaceFieldSelectionWarningParams = {
  directiveCoords: string;
  fieldCoords: string;
  fieldSet: string;
  selection: string;
  subgraphName: SubgraphName;
};

export type UnsupportedDirectiveWarningParams = {
  directiveName: DirectiveName;
  subgraphName: SubgraphName;
};

export type CoercedScopesArgumentWarningParams = {
  argumentName: ArgumentName;
  coords: string;
  directiveName: DirectiveName;
  subgraphName: SubgraphName;
  originalValue: string;
  coercedValue: string;
};

export type OverrideDirectiveLabelArgumentWarningParams = {
  coords: string;
  subgraphName: SubgraphName;
};

export type UnsupportedCacheTagLocationWarningParams = {
  coords: string;
  subgraphName: SubgraphName;
};

export type InconsistentCacheTagFormatsWarningParams = {
  coords: string;
  formatsBySubgraphName: Map<SubgraphName, Set<string>>;
};
