import { gql } from '@apollo/client';

export const GET_DESTINATION_CATEGORIES = gql`
  query GetDestinationCategories {
    destinationCategories {
      categories {
        name
        description
        items {
          type
          testConnectionSupported
          supportedExporterSettings
          displayName
          imageUrl
          supportedSignals {
            logs {
              supported
            }
            metrics {
              supported
            }
            traces {
              supported
            }
            profiles {
              supported
            }
          }
          fields {
            name
            displayName
            componentType
            componentProperties
            secret
            initialValue
            renderCondition
            hideFromReadData
            customReadDataLabels {
              condition
              title
              value
            }
          }
        }
      }
    }
  }
`;

export const GET_POTENTIAL_DESTINATIONS = gql`
  query GetPotentialDestinations {
    potentialDestinations {
      type
      fields
    }
  }
`;

export const GET_DESTINATIONS = gql`
  query GetDestinations {
    computePlatform {
      destinations {
        id
        name
        disabled
        dataStreamNames
        fields
        exportedSignals {
          logs
          metrics
          traces
          profiles
        }
        destinationType {
          type
          imageUrl
          displayName
          supportedExporterSettings
          supportedSignals {
            logs {
              supported
            }
            metrics {
              supported
            }
            traces {
              supported
            }
            profiles {
              supported
            }
          }
        }
        conditions {
          status
          type
          reason
          message
        }
        exporterSettings {
          exportTimeout
          sizer {
            byMiB {
              queueSizeMiB
              batchSizeMinMiB
              batchSizeMaxMiB
            }
            byItems {
              queueSizeItems
              batchSizeMinItems
              batchSizeMaxItems
            }
          }
          numParallelExports
          flushTimeout
          retry {
            enabled
            initialInterval
            maxInterval
            maxElapsedTime
            multiplier
          }
        }
      }
    }
  }
`;
